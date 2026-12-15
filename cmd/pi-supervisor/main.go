// pi-supervisor — systemd user daemon supervising long-running pi RPC
// delegations (spawn/resume rounds, session monitoring, instant-exit
// strikes) with a Unix-socket control API.
//
// The CLI is cobra (command tree, flags, help, generated completions) with
// viper for configuration precedence: explicit flag > PI_SUPERVISOR_* env >
// optional config file > built-in default. Exit codes are a contract the test
// suite and scripts depend on: 2 = usage/validation, 1 = runtime/daemon
// refused, 0 = success. See the exit constants and main().
package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/viper"

	"pi-supervisor/internal/control"
	"pi-supervisor/internal/job"
	"pi-supervisor/internal/journal"
	"pi-supervisor/internal/notify"
	"pi-supervisor/internal/supervisor"
	"pi-supervisor/internal/version"
)

// Exit codes, kept as named constants because the test suite asserts on them.
const (
	exitOK      = 0
	exitRuntime = 1
	exitUsage   = 2
)

// Sentinels that classify a failure as usage-class (exit 2), matching the
// pre-cobra behavior: errUsage covers bad operator input, errUnreachable
// covers "no daemon on the socket" (there is simply nothing to answer).
var (
	errUsage       = errors.New("usage")
	errUnreachable = errors.New("daemon not reachable")
)

func socketPath() string {
	if p := os.Getenv("PI_SUPERVISOR_SOCK"); p != "" {
		return p
	}
	if p := viper.GetString("socket"); p != "" {
		return p
	}
	rt := os.Getenv("XDG_RUNTIME_DIR")
	if rt == "" {
		rt = "/tmp"
	}
	return filepath.Join(rt, "pi-supervisor.sock")
}

// initConfig wires viper: optional ~/.config/pi-supervisor/config.yaml plus
// PI_SUPERVISOR_SOCKET / PI_SUPERVISOR_CONFIG env overrides for `socket`. A
// missing config file is not an error — every value has an env or default
// fallback.
func initConfig() {
	viper.SetDefault("socket", "")
	viper.SetDefault("version", "dev") // overridden by -ldflags -X at release build
	// Janitor knobs (ADR-0025 §1): flat keys, daemon-level, no CLI flags.
	viper.SetDefault("janitor_enabled", true)
	viper.SetDefault("janitor_interval", time.Hour)
	viper.SetDefault("janitor_archive_after", 168*time.Hour)
	if v := os.Getenv("PI_SUPERVISOR_SOCKET"); v != "" {
		viper.SetDefault("socket", v)
	}
	if cfg := os.Getenv("PI_SUPERVISOR_CONFIG"); cfg != "" {
		viper.SetConfigFile(cfg)
	} else {
		home, _ := os.UserHomeDir()
		viper.AddConfigPath(filepath.Join(home, ".config", "pi-supervisor"))
		viper.SetConfigName("config")
		viper.SetConfigType("yaml")
	}
	viper.SetEnvPrefix("PI_SUPERVISOR") // ADR-0008: env > config > default
	viper.AutomaticEnv()
	_ = viper.ReadInConfig() // absent config is fine
}

// runDaemon is ExecStart: load jobs, serve control socket, monitor, ready.
func runDaemon() {
	_ = os.MkdirAll(job.JobsDir(), 0o755)
	_ = os.MkdirAll(job.StateDir(), 0o755)

	sup := supervisor.New()
	// Janitor knobs are daemon-level (ADR-0025): resolved here, handed to the
	// supervisor once — the goroutine never reads viper directly.
	sup.SetJanitorConfig(
		viper.GetBool("janitor_enabled"),
		viper.GetDuration("janitor_interval"),
		viper.GetDuration("janitor_archive_after"),
	)
	if err := sup.LoadJobs(); err != nil {
		fmt.Fprintf(os.Stderr, "load jobs: %v\n", err)
		journal.L().Error("jobs_load_failed", "err", err.Error())
	} else {
		journal.L().Info("jobs_loaded", "dir", job.JobsDir(), "count", len(sup.JobNames()))
	}
	stop := make(chan struct{})
	go control.Serve(socketPath(), sup, stop)
	go sup.Monitor(stop)
	// Sweep unacked bulk_resolve requests: an unattended campaign must never
	// wedge on a gate nobody will visit (ADR-0012 §2.3).
	go sup.ExpireAcks(stop)
	// Terminal jobs self-archive (ADR-0025): sweep #1 fires inside the
	// goroutine, right after the jobs load above.
	go sup.Janitor(stop)
	// One sd_notify beat carries both the watchdog ping and STATUS=<n>
	// parallel pi session(s) running, visible in `systemctl status`. The
	// second return value appends the fatal-job note to that same line.
	go notify.BeatStatus(stop, sup.StatusLine)

	sigCh := make(chan os.Signal, 2)
	signal.Notify(sigCh, syscall.SIGTERM, syscall.SIGINT)
	go func() {
		<-sigCh
		journal.L().Info("shutdown", "signal", "SIGTERM/SIGINT")
		_ = notify.Send("STOPPING=1")
		sup.Shutdown()
		journal.L().Info("shutdown_complete")
		os.Exit(0)
	}()

	if err := notify.Send("READY=1"); err != nil {
		fmt.Fprintf(os.Stderr, "sd_notify READY: %v\n", err)
		journal.L().Warn("notify_ready_failed", "err", err.Error())
	}
	// The human banner stays verbatim (external tooling and the lifecycle
	// test key on its text); the journal line next to it is the queryable
	// form: `journalctl --user -u pi-supervisor -o cat | grep daemon_ready`
	// answers "did the daemon come up?" without scraping the banner.
	fmt.Println("pi-supervisor ready at", socketPath())
	journal.L().Info("daemon_ready", "socket", socketPath())
	select {} // loops run in goroutines
}

// sendCTL performs one-shot request/response against the running daemon and
// renders the reply. The returned error is mapped to an exit code by main().
func sendCTL(req control.Request) error {
	c, err := net.Dial("unix", socketPath())
	if err != nil {
		return fmt.Errorf("%w at %s: %w", errUnreachable, socketPath(), err)
	}
	defer c.Close()
	line, _ := json.Marshal(req)
	if _, err := c.Write(append(line, '\n')); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	respData, err := io.ReadAll(c)
	if err != nil {
		return fmt.Errorf("read: %w", err)
	}
	var resp control.Response
	if err := json.Unmarshal(respData, &resp); err != nil {
		return fmt.Errorf("bad response: %s", string(respData))
	}
	if !resp.OK {
		if req.Cmd == "steer" {
			// The report is the answer even when the steer failed.
			printSteer(resp)
		}
		return errors.New(resp.Error)
	}
	if req.Cmd == "steer" {
		printSteer(resp)
		return nil
	}
	// Status stdout is a machine contract (jq): renderData prints exactly one
	// JSON document, so the reply is pipeable whole.
	renderData(resp.Data)
	return nil
}

// renderData prints a response payload as the command's whole stdout. The
// status output is a machine contract (jq): exactly one JSON document and
// nothing else — `pr_url` travels inside the JSON (ADR-0006), so the old
// trailing `pr <url>` grep line is gone. A JSON array of strings (logs)
// decodes into []any and prints one line per entry; anything else is one
// indented JSON document. A nil payload (start/stop/reload) prints nothing.
func renderData(data any) {
	if data == nil {
		return
	}
	if arr, isArr := data.([]any); isArr && len(arr) > 0 {
		strs := make([]string, 0, len(arr))
		for _, v := range arr {
			s, ok := v.(string)
			if !ok {
				strs = nil
				break
			}
			strs = append(strs, s)
		}
		if strs != nil {
			for _, s := range strs {
				// renderData's own stdout: there is no upstream to report a
				// write failure to, and the exit code stays 0 either way.
				_, _ = fmt.Println(s)
			}
			return
		}
	}
	out, _ := json.MarshalIndent(data, "", "  ")
	fmt.Println(string(out))

}

// printSteer renders a steer report: where the frame was sent, then what pi
// actually did with it (ADR-0005). The outcome line is the whole point —
// never print a bare success for a frame nobody acknowledged. An interrupt
// steer also states that the running turn was asked to stop (ADR-0007).
func printSteer(resp control.Response) {
	raw, err := json.Marshal(resp.Data)
	if err != nil {
		fmt.Printf("steer: %v (no report)\n", err)
		return
	}
	var r job.SteerReport
	if err := json.Unmarshal(raw, &r); err != nil {
		fmt.Printf("steer: %s (no report)\n", string(raw))
		return
	}
	live := "no live round"
	if r.LiveRound {
		live = "live round"
	}
	outcome := r.Outcome
	if outcome == "" {
		outcome = "not sent"
	}
	fmt.Printf("steer  job=%s round=%d (%s, pi pid %d)\n", r.Job, r.Round, live, r.ClientPID)
	if r.Interrupted {
		fmt.Printf("       interrupt  SIGINT sent to pi process group (-%d): current turn asked to stop\n", r.ClientPID)
	}
	fmt.Printf("       session  %s\n", orDash(r.SessionPath))
	fmt.Printf("       ctrl     %s\n", orDash(r.CtrlPath))
	if r.FrameID != "" {
		fmt.Printf("       frame    %s\n", r.FrameID)
	}
	fmt.Printf("       ack      %s\n", orDash(r.AckPath))
	line := "       outcome " + outcome
	if r.DelayMS > 0 {
		line += fmt.Sprintf(" after %dms", r.DelayMS)
	}
	if r.Outcome != "" {
		line += fmt.Sprintf("  (waited %dms)", r.WaitedMS)
	}
	fmt.Println(line)
	if r.Detail != "" {
		fmt.Printf("       detail  %s\n", r.Detail)
	}
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}

// watchFooter prints what an LLM should do next with this event, targeted at
// the job's worktree (ADR-0003: the message instructs the next action).
func watchFooter(ev map[string]any) {
	name, _ := ev["job"].(string)
	wt, _ := ev["worktree"].(string)
	if wt == "" {
		wt = "."
	}
	kind, _ := ev["event"].(string)
	info, _ := ev["info"].(string)
	rc, _ := ev["rc"].(float64)
	round, _ := ev["round"].(float64)
	sess, _ := ev["session_path"].(string)

	// Transcript tail: the last couple of session JSONL lines, plus where the
	// rest lives. Missing/empty transcript prints nothing extra.
	if sess != "" {
		if lines := job.TailLines(sess, 2, 300); len(lines) > 0 {
			fmt.Printf("last session JSONL lines (%s):\n", sess)
			for _, ln := range lines {
				fmt.Printf("  %s\n", ln)
			}
			fmt.Printf("  (rest of the transcript: `tail -n 50 %s` or pi_session.py watch)\n", sess)
		}
	}

	fmt.Println("—")
	if pr, _ := ev["pr_url"].(string); pr != "" {
		fmt.Printf("pull request: %s\n", pr)
	}
	switch kind {
	case "round_done":
		rcmsg := "rc=0"
		if rc != 0 {
			rcmsg = fmt.Sprintf("rc=%d", int(rc))
		}
		fmt.Printf("LLM next steps for %s (round %v, %s):\n", name, int(round), rcmsg)
		fmt.Printf("  1. confirm only expected changes — `git -C %s diff --stat`\n", wt)
		fmt.Printf("   2. scan the round log — `tail -n 40 /tmp/pi_%s_run.log`\n", name)
		if rc != 0 {
			fmt.Printf("   3. off-course or error — `pi-supervisor steer %s \"...\"` (end of turn) or\n", name)
			fmt.Printf("      `pi-supervisor steer --interrupt %s \"...\"` to stop mid-turn. Then proceed\n", name)
		}
		fmt.Printf("  re-arm: pi-supervisor watch %s   (background+notify=true)\n", name)
	case "reviewing":
		// NOT terminal (ADR-0012 §4.1): the build job is done but the review
		// campaign owns the loop. Saying "the run is over" here would be a lie
		// and would make the LLM stop watching a live campaign.
		fmt.Printf("BUILD DONE — %s entered its review campaign. The job is NOT over.\n", name)
		fmt.Printf("LLM: the daemon now owns the outer loop (poll threads -> decide -> enforce\n")
		fmt.Printf("rounds); pi fixes one round's findings at a time. Nothing to do but watch:\n")
		fmt.Printf("  re-arm: pi-supervisor watch %s   (background+notify=true)\n", name)
	case "review_round_done":
		fmt.Printf("Review round progress for %s — %s\n", name, info)
		fmt.Printf("  LLM: no action; the daemon decides the next round. Read progress with\n")
		fmt.Printf("  `pi-supervisor status %s` (the `review` block) or the shim's list_threads.\n", name)
		fmt.Printf("  re-arm: pi-supervisor watch %s\n", name)
	case "review_done":
		fmt.Printf("REVIEW CAMPAIGN COMPLETE — %s: 0 open threads and CI passing.\n", name)
		fmt.Printf("LLM: verify, then hand off — `git -C %s diff --stat origin/HEAD`, and check\n", wt)
		fmt.Printf("that every thread got an inline reply. THE OWNER MERGES: do not merge.\n")
		fmt.Println("No re-arm: the campaign is finished.")
	case "review_exhausted":
		fmt.Printf("REVIEW BUDGET EXHAUSTED — %s: %s\n", name, info)
		fmt.Printf("LLM: threads are still open. Check the shim's list_threads for what is left,\n")
		fmt.Printf("then re-arm with more budget: pi-supervisor review %s --pr N --rounds N\n", name)
	case "job_archived":
		fmt.Printf("ARCHIVED — %s: %s\n", name, info)
		fmt.Printf("The janitor moved the def to jobs/_archive/ and quarantined the session\n")
		fmt.Printf("(ADR-0025, move-only: nothing deleted). Restore: mv " +
			"~/.pi/supervisor/jobs/_archive/<name>.json ~/.pi/supervisor/jobs/ && pi-supervisor reload\n")
	case "review_threads_appeared":
		// NOT terminal: the job is long finished, but the PR just gained
		// findings that nothing will answer, because every review verb needs a
		// live round and the campaign was consumed (ADR-0012 follow-up).
		fmt.Printf("NEW REVIEW THREADS AFTER THE CAMPAIGN CLOSED — %s: %s\n", name, info)
		fmt.Printf("LLM: these have NO answering round: the campaign is one-shot and every\n")
		fmt.Printf("review verb requires a live round, so they will sit unanswered until a\n")
		fmt.Printf("new campaign is armed. Start one:\n")
		fmt.Printf("  pi-supervisor review %s --pr <N>\n", name)
		fmt.Printf("Then triage with the shim's list_threads, answer each thread inline, and\n")
		fmt.Printf("resolve it. Do NOT merge on the strength of a clean earlier campaign.\n")
		fmt.Printf("  re-arm: pi-supervisor watch %s\n", name)
	case "review_gate_error":
		fmt.Printf("Review state unreadable — %s: %s\n", name, info)
		fmt.Printf("LLM: the campaign is still running; this is a read failure, not a verdict.\n")
		fmt.Printf("If it repeats, check GitHub auth, then `pi-supervisor status %s`.\n", name)
	case "review_armed":
		fmt.Printf("Review armed for %s — %s\n", name, info)
		fmt.Printf("Monitor: pi-supervisor watch %s   | status: pi-supervisor status %s\n", name, name)
	case "review_auto_armed":
		fmt.Printf("Auto-review armed for %s. It fires once when the completion gate closes on\n", name)
		fmt.Printf("an open PR, then posts the CodeRabbit trigger and waits out the warmup.\n")
		fmt.Printf("Nothing to do until then: pi-supervisor watch %s\n", name)
	case "review_skipped":
		fmt.Printf("Review skipped — %s: %s\n", name, info)
		fmt.Printf("LLM: no campaign was armed. Common causes: no PR was linked in the\n")
		fmt.Printf("transcript, the PR is merged/closed, or CodeRabbit produced no threads\n")
		fmt.Printf("after the warmup. Start one manually with:\n")
		fmt.Printf("  pi-supervisor review %s --pr N\n", name)
	case "bulk_resolve_requested":
		fmt.Printf("Bulk resolve requested for %s — %s\n", name, info)
		fmt.Printf("LLM: nothing was closed yet. An audit comment is on the PR. Apply it with\n")
		fmt.Printf("  pi-supervisor ack %s --event <ack_id>\n", name)
		fmt.Printf("or let it expire (unacked requests close nothing — the safe default).\n")
	case "bulk_resolve_applied":
		fmt.Printf("Bulk resolve applied for %s — %s\n", name, info)
		fmt.Printf("  re-arm: pi-supervisor watch %s\n", name)
	case "bulk_resolve_expired":
		fmt.Printf("Bulk resolve EXPIRED unacked for %s — %s\n", name, info)
		fmt.Printf("LLM: those threads are still OPEN and were not closed. Re-request if the\n")
		fmt.Printf("call is still right: _pi-supervisor-review bulk_resolve --job %s --pr N --reason \"...\"\n", name)
	case "instant_exit":
		fmt.Printf("LLM: context-exhaustion strike (%s). Check provider errors in\n", info)
		fmt.Printf("`/tmp/pi_%s_run.log`; `pi-supervisor steer %s \"...\"` or `--set-model`,\n", name, name)
		fmt.Printf("or 3 strikes -> fatal. Re-arm: pi-supervisor watch %s\n", name)
	case "backoff":
		fmt.Printf("Idle — %s before the next round, no action needed.\n", info)
		fmt.Printf("Re-arm: pi-supervisor watch %s   (background+notify=true)\n", name)
	case "done":
		// ADR-0027 decision 3: name the ACTUAL completion reason. The daemon
		// distinguishes it on the event info (marker detected in the transcript
		// vs a complete final report, ADR-0020); claiming "reached its marker"
		// unconditionally lied for every report-driven close.
		if strings.Contains(info, "final report") {
			fmt.Printf("THE RUN IS OVER — %s closed on its final report (ADR-0020).\n", name)
		} else {
			fmt.Printf("THE RUN IS OVER — %s reached its marker.\n", name)
		}
		fmt.Printf("LLM: confirm deliverables — `git -C %s diff --stat` and the final report.\n", wt)
		fmt.Println("No re-arm: the job will not emit further events.")
	case "fatal":
		fmt.Printf("RUN HALTED — %s is fatal: %s\n", name, info)
		fmt.Printf("LLM: review `/tmp/pi_%s_run.log` + final report; resume later with\n", name)
		fmt.Printf("`pi-supervisor start %s` after correcting, or kill if settled. No re-arm.\n", name)
	case "stopped":
		// The info string carries WHO stopped it (ADR-0017): an operator
		// stop reads as intent, a daemon shutdown as "nobody ended the
		// campaign — a re-arming watch will resume it". Never hardcode.
		fmt.Printf("%s — %s paused at round %.0f.\n", info, name, round)
		fmt.Printf("Re-arm: pi-supervisor watch %s   (background+notify=true) — re-arming resumes a daemon-shutdown job.\n", name)
	case "task_completed":
		// Non-terminal (ADR-0014 §5): the job keeps running. Task text is
		// DATA: escape terminal control characters, never execute it, and
		// bound its length visibly.
		tid, _ := ev["task_id"].(string)
		subj, _ := ev["task"].(map[string]any)["subject"].(string)
		desc, _ := ev["task"].(map[string]any)["description"].(string)
		owner, _ := ev["task"].(map[string]any)["owner"].(string)
		fmt.Printf("TASK COMPLETED — %s: %s (round %v)\n", name, cleanTaskText(tid+": "+subj), round)
		if desc != "" {
			fmt.Printf("  %s\n", cleanTaskText(desc))
		}
		if owner != "" {
			fmt.Printf("  owner: %s\n", cleanTaskText(owner))
		}
		fmt.Printf("  job still running — task completion is plugin-reported state, not verification.\n")
		fmt.Printf("  re-arm: pi-supervisor watch %s   (background+notify=true)\n", name)
	case "task_lookup_failed":
		tid, _ := ev["task_id"].(string)
		reason, _ := ev["reason"].(string)
		fmt.Printf("TASK COMPLETION NOT CONFIRMED — %s: task %s (%s)\n", name, cleanTaskText(tid), reason)
		fmt.Printf("LLM: TaskUpdate looked completed but the plugin's JSON did not " +
			"confirm it. No completion was claimed; the job keeps running.\n")
		fmt.Printf("  check the task list (TaskList), then re-arm: pi-supervisor watch %s\n", name)
	case "job_started":
		fmt.Printf("Job %s launched at %s.\n", name, wt)
		fmt.Printf("Monitor: pi-supervisor watch %s   | status: pi-supervisor status %s\n", name, name)
	default:
		fmt.Printf("next: re-arm (background+notify): pi-supervisor watch %s | status: pi-supervisor status %s\n", name, name)
	}
}

// cleanTaskText escapes terminal control characters in plugin-sourced task
// text and bounds its display length (ADR-0014 §4: task text is data, never
// instructions, and a display truncation must be visible).
func cleanTaskText(s string) string {
	if len(s) > 400 {
		s = s[:400] + "…(truncated)"
	}
	var b strings.Builder
	for _, r := range s {
		if r == '\n' || r == '\r' || r == '\t' || (
		// C0 controls except the handled whitespace above.
		r < 0x20 || r == 0x7f || (r >= 0x80 && r < 0xa0)) {
			if r != '\n' && r != '\r' && r != '\t' {
				fmt.Fprintf(&b, "\\x%02x", r)
				continue
			}
		}
		b.WriteRune(r)
	}
	return b.String()
}

// watchReconnectDelays is the backoff schedule for recovering a SEVERED
// watch stream (the daemon went away mid-wait — systemd Restart=on-failure
// restart, operator bounce). A live stream is worth recovering: on reconnect
// the watch request is re-issued and the daemon re-derives state server-side
// (Watch's precheck), so a terminal event that fired during the gap is still
// delivered — the missed-fatal class this exists for. Exhausting the schedule
// exits 1 with the re-arm instructions, never silently.
var watchReconnectDelays = []time.Duration{
	2 * time.Second, 5 * time.Second, 10 * time.Second, 20 * time.Second, 30 * time.Second,
}

// reconnectDelay returns the wait before reconnect attempt n (0-based) and
// false when the schedule is exhausted.
func reconnectDelay(attempt int) (time.Duration, bool) {
	if attempt >= len(watchReconnectDelays) {
		return 0, false
	}
	return watchReconnectDelays[attempt], true
}

// lostConn prints the connection-lost recovery footer (ADR-0003): the watch
// never exits without saying how to recover.
func lostConn(job string, why string) {
	fmt.Fprintf(os.Stderr, "watch connection lost (%s) — check: systemctl --user status pi-supervisor, then re-arm: pi-supervisor watch %s\n", why, job)
}

// watchCtl blocks on the control socket and prints events as they arrive.
// Exit 0 on an event (with a footer of next steps), 1 when the stream is
// severed AND reconnecting fails (daemon down beyond the reconnect budget),
// 2 on usage errors. It owns its exits because it streams and must
// distinguish each terminal condition; the tests pin all three codes.
//
// A severed stream that HAD delivered its watch_ack is retried: the daemon
// re-derives the job state on the re-issued watch (precheck on a terminal
// job), so the fatal fired during the gap still reaches the client. A
// connection that never answered is not a restart — that exits 1 at once.
func watchCtl(req control.Request, terminal bool) {
	acked := false // a connection answered with watch_ack at least once
	for attempt := 0; ; {
		c, err := net.Dial("unix", socketPath())
		if err != nil {
			if !acked {
				fatalf("daemon not reachable at %s: %v", socketPath(), err)
			}
			d, ok := reconnectDelay(attempt)
			if !ok {
				lostConn(req.Job, "daemon unreachable past reconnect budget")
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "daemon unreachable — reconnecting in %s (attempt %d/%d)\n",
				d, attempt+1, len(watchReconnectDelays))
			time.Sleep(d)
			attempt++
			continue
		}
		line, _ := json.Marshal(req)
		if _, err := c.Write(append(line, '\n')); err != nil {
			_ = c.Close()
			d, ok := reconnectDelay(attempt)
			if !ok {
				lostConn(req.Job, "write failed past reconnect budget")
				os.Exit(1)
			}
			fmt.Fprintf(os.Stderr, "watch write failed (%v) — reconnecting in %s\n", err, d)
			time.Sleep(d)
			attempt++
			continue
		}

		sc := bufio.NewScanner(c)
		sc.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		sawAck := false
		for sc.Scan() {
			var resp control.Response
			if err := json.Unmarshal(sc.Bytes(), &resp); err != nil {
				continue
			}
			if !resp.OK {
				fmt.Fprintln(os.Stderr, "error:", resp.Error)
				os.Exit(2)
			}
			ev, isEvent := resp.Data.(map[string]any)
			if isEvent && ev["type"] == "watch_ack" {
				w := req.Job
				if w == "" {
					w = "*"
				}
				if acked {
					fmt.Println("reconnected — still watching", w, "(Ctrl-C to stop)")
				} else {
					acked = true
					fmt.Println("watching", w, "— blocked until the supervisor sends data (Ctrl-C to stop)")
				}
				sawAck = true
				attempt = 0 // a healthy stream restores the full budget
				continue
			}
			if !isEvent {
				continue // unexpected non-map payload; ignore
			}
			out, _ := json.Marshal(ev)
			fmt.Println(string(out))
			kind, _ := ev["event"].(string)
			watchFooter(ev)
			switch kind {
			case "done", "fatal", "stopped", "review_done", "review_exhausted",
				// ADR-0025: the janitor removed the job — its run is over and
				// everything it said was said. Terminal (invariant 22's sync
				// rule: written here together with events.Terminal).
				"job_archived",
				// ADR-0014 (owner decision): a task completion RELEASES the
				// watch even under -t — the LLM wakes, trust-but-verifies the
				// task, and re-arms while the job continues in the background.
				// Deliberately NOT in events.Terminal(): the job is not done,
				// the daemon keeps streaming; only this client exits. The
				// footer below always says re-arm, never "run over".
				"task_completed", "task_lookup_failed":
				os.Exit(0)
			default:
				if !terminal {
					os.Exit(0)
				}
			}
		}
		_ = c.Close()
		// Stream ended. Terminal/one-shot exits happened above, so this is
		// either a severed live stream (reconnect) or a connection that never
		// answered (not a restart — the old immediate failure).
		if !acked && !sawAck {
			lostConn(req.Job, "daemon closed without answering")
			os.Exit(1)
		}
		d, ok := reconnectDelay(attempt)
		if !ok {
			lostConn(req.Job, "stream severed past reconnect budget")
			os.Exit(1)
		}
		if sawAck {
			fmt.Fprintf(os.Stderr, "watch connection lost — reconnecting in %s (attempt %d/%d)\n",
				d, attempt+1, len(watchReconnectDelays))
		}
		time.Sleep(d)
		attempt++
	}
}

func fatalf(f string, args ...any) {
	fmt.Fprintf(os.Stderr, f+"\n", args...)
	os.Exit(exitUsage)
}

func newRootCmd() *cobra.Command {
	root := &cobra.Command{
		Use:   "pi-supervisor",
		Short: "Supervise long-running pi RPC delegations",
		Long: "pi-supervisor runs as a systemd --user daemon that spawns/resumes\n" +
			"pi RPC rounds, monitors sessions, and answers queries over a\n" +
			"Unix socket. This CLI is the control surface: run the daemon\n" +
			"(`run`) or query/steer it (status/start/stop/restart/steer/logs/watch).\n" +
			"Use `restart --fresh` to discard a poisoned session and start anew.",
		SilenceUsage:  true,
		SilenceErrors: true,
		// No subcommand = usage-class failure, as before the cobra migration.
		RunE: func(cmd *cobra.Command, args []string) error {
			return fmt.Errorf("%w: see 'pi-supervisor --help'", errUsage)
		},
	}
	// Flag parse errors are usage errors (exit 2), matching pre-cobra.
	root.SetFlagErrorFunc(func(_ *cobra.Command, err error) error {
		return fmt.Errorf("%w: %w", errUsage, err)
	})
	root.CompletionOptions.HiddenDefaultCmd = true // we ship our own `completion install`

	root.AddCommand(
		newRunCmd(),
		newStatusCmd(),
		newJobCmd("start"),
		newJobCmd("stop"),
		newRestartCmd(),
		newSteerCmd(),
		newLogsCmd(),
		newReloadCmd(),
		newWatchCmd(),
		newJobDefCmd(),
		newReviewCmd(),
		newReviewRecheckCmd(),
		newAckCmd(),
		newReviewActionCmd(),
		newVersionCmd(),
		newCompletionCmd(root),
	)
	return root
}

func newRunCmd() *cobra.Command {
	return &cobra.Command{
		Use:    "run",
		Short:  "Run the supervisor daemon (ExecStart for the systemd unit)",
		Hidden: true, // invoked by systemd, not by hand
		Args:   cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			runDaemon()
			return nil
		},
	}
}

func newStatusCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "status [job]",
		Short:             "Show job status (all jobs when no name is given)",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeJobNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			req := control.Request{Cmd: "status"}
			if len(args) == 1 {
				req.Job = args[0]
			}
			return sendCTL(req)
		},
	}
}

// newRestartCmd implements `pi-supervisor restart <job> [--fresh]` (ADR-0010).
// Without --fresh it's a plain stop+start (resume the same session). With
// --fresh the daemon quarantines the transcript and starts a brand-new one.
func newRestartCmd() *cobra.Command {
	var fresh bool
	c := &cobra.Command{
		Use:               "restart <job>",
		Short:             "Restart a job (stop then start, or start fresh with --fresh)",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeJobNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			return sendCTL(control.Request{Cmd: "restart", Job: args[0], Fresh: fresh})
		},
	}
	c.Flags().BoolVar(&fresh, "fresh", false,
		"quarantine the current session transcript and start a brand-new one "+
			"(round counter resets, brief+cont re-read from disk)")
	return c
}

func newJobCmd(verb string) *cobra.Command {
	return &cobra.Command{
		Use:               verb + " <job>",
		Short:             strings.ToUpper(verb[:1]) + verb[1:] + " a job",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: completeJobNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			return sendCTL(control.Request{Cmd: verb, Job: args[0]})
		},
	}
}

func newSteerCmd() *cobra.Command {
	var noWait, interrupt bool
	c := &cobra.Command{
		Use:   "steer <job> <text...>",
		Short: "Send a steer message to a running round",
		Long: "steer wraps prose into a prompt frame and delivers it to the live\n" +
			"round's pi process (ADR-0005). It reports where the frame went and\n" +
			"what pi did with it. With --interrupt, pi's process group is\n" +
			"SIGINTed first so the current turn is asked to stop and this steer\n" +
			"is what pi picks up next (ADR-0007).",
		Args: cobra.MinimumNArgs(2), // <job> + at least one text token
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return completeJobNames(cmd, args, toComplete)
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			return sendCTL(control.Request{
				Cmd:       "steer",
				Job:       args[0],
				Text:      strings.Join(args[1:], " "),
				NoWait:    noWait,
				Interrupt: interrupt,
			})
		},
	}
	c.Flags().BoolVarP(&noWait, "no-wait", "n", false, "return once the frame is on disk, without waiting for pi's ack")
	c.Flags().BoolVarP(&interrupt, "interrupt", "i", false, "SIGINT pi's process group first so the current turn stops and this steer is next")
	return c
}

func newLogsCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "logs <job> [n]",
		Short: "Show the last n lines of a job's run log (default all)",
		Args:  cobra.RangeArgs(1, 2),
		ValidArgsFunction: func(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
			if len(args) == 0 {
				return completeJobNames(cmd, args, toComplete)
			}
			return nil, cobra.ShellCompDirectiveNoFileComp
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			req := control.Request{Cmd: "logs", Job: args[0]}
			if len(args) > 1 {
				req.N, _ = strconv.Atoi(args[1])
			}
			return sendCTL(req)
		},
	}
}

func newReloadCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "reload",
		Short: "Reload job definitions from disk",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			return sendCTL(control.Request{Cmd: "reload"})
		},
	}
}

func newWatchCmd() *cobra.Command {
	var terminal bool
	c := &cobra.Command{
		Use:               "watch [job]",
		Short:             "Stream job events until a terminal one (default: all jobs)",
		Args:              cobra.MaximumNArgs(1),
		ValidArgsFunction: completeJobNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			req := control.Request{Cmd: "watch"}
			if len(args) == 1 {
				req.Job = args[0]
			}
			watchCtl(req, terminal) // watchCtl owns its exit codes
			return nil
		},
	}
	c.Flags().BoolVarP(&terminal, "terminal", "t", false, "keep streaming after non-terminal events")
	return c
}

// newVersionCmd prints the build-time version (ADR-0009). The version is
// injected at link time by -ldflags="-X internal/version.ver=<commit>";
// without injection it reads "dev", so a plain `go build` is still identified.
func newVersionCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "version",
		Short: "Print the pi-supervisor version",
		Long: "pi-supervisor is versioned by the git commit it was built from\n" +
			"(" + viper.GetString("version") + "). When built from a clean tree,\n" +
			"this prints that commit id; a developer `go build` without -ldflags\n" +
			"prints 'dev'.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Println("pi-supervisor", version.Version())
			return nil
		},
	}
}

// completeJobNames offers known job names (from ~/.pi/supervisor/jobs/*.json)
// for shell completion. It never touches the daemon and never fails the tab.
func completeJobNames(cmd *cobra.Command, args []string, toComplete string) ([]string, cobra.ShellCompDirective) {
	entries, err := os.ReadDir(job.JobsDir())
	if err != nil {
		return nil, cobra.ShellCompDirectiveNoFileComp
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		names = append(names, strings.TrimSuffix(e.Name(), ".json"))
	}
	return names, cobra.ShellCompDirectiveNoFileComp
}

func main() {
	initConfig()
	root := newRootCmd()
	_, err := root.ExecuteC()
	if err == nil {
		os.Exit(exitOK)
	}
	// One error print for every failure path. Exit-code mapping:
	//   usage / no-daemon        -> 2 (pre-cobra behavior, pinned by tests)
	//   daemon refused / bad rsp -> 1
	//   cobra arg/flag validation -> 2
	fmt.Fprintln(os.Stderr, "error:", err)
	switch {
	case errors.Is(err, errUsage), errors.Is(err, errUnreachable), isCobraUsageError(err):
		os.Exit(exitUsage)
	default:
		// A review refusal carries its own exit class: 2 when the caller must
		// change the call (usage / no live round / not-answered), 1 when it may
		// retry (auth / rate limit / GitHub error). Branching on the reason
		// keeps that decision out of the message text (ADR-0012 §2.4).
		if rf, ok := errors.AsType[*reviewFailure](err); ok {
			os.Exit(rf.ExitCode())
		}
		os.Exit(exitRuntime)
	}
	_ = bufio.NewReader // silence if unused after refactors
}

// isCobraUsageError reports whether err came from cobra's own command lookup /
// argument validation (as opposed to a RunE handler's own error). Those are
// usage-class (exit 2). Cobra exposes no typed error for these, so match the
// stable message prefixes it produces.
func isCobraUsageError(err error) bool {
	msg := err.Error()
	for _, s := range []string{
		"unknown command",
		"unknown shorthand flag",
		"unknown flag",
		"flag needs an argument",
		"required flag",
		"invalid argument",
		// cobra's Args validators: ExactArgs -> "accepts 1 arg(s)", NoArgs /
		// MaximumNArgs -> "accepts no/at most ...", RangeArgs -> "accepts
		// between ...", MinimumNArgs -> "requires at least ..."
		"accepts ",
		"requires at least",
		"requires exactly",
	} {
		if strings.Contains(msg, s) {
			return true
		}
	}
	return false
}
