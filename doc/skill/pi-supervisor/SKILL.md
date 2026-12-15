---
name: pi-supervisor
version: 1.13.0
author: Antoine Aflalo (Belphemur), Hermes Agent
license: MIT
platforms: [linux]
description: "Supervise long-running pi delegations via a systemd daemon."
metadata:
  hermes:
    tags: [Coding-Agent, Pi, Orchestrator, Long-Running, Supervision, systemd]
    related_skills: [pi-orchestrator, pi, answer-code-review, agent-delegation-pitfalls]
---

# pi Supervisor Daemon (Go + systemd)

`pi-supervisor` is a Go 1.27 daemon (systemd `--user`, `Type=notify`, watchdog)
that runs the pi RPC resume loop for named jobs: spawns `pi --mode rpc` rounds
through its own Go client (no Python), resumes the same session JSONL across
rounds, classifies deaths, backs off adaptively, and answers queries over a
Unix socket. It replaces the bash `pi_supervisor.sh` for anything that must
outlive the launching agent. The CLI is cobra + viper (ADR-0008): every
subcommand has its own `--help`, tab-completion is installed for every shell
found on PATH, and `steer --interrupt` can drop the running turn.

Canonical source + docs live in `/home/balor/workspace/pi-supervisor`
(`AGENTS.md`, `doc/adr/`, `doc/skill/pi-supervisor/` — this skill is a symlink
into that doc folder, so edit it there).

## When to use

- Multi-hour pi campaigns that must survive agent lifecycle teardown, context
  compression, or a Hermes restart.
- Any run where you want to ASK the supervisor what's happening
  (`pi-supervisor status`) instead of grepping session files.
- Do NOT use for short one-shot delegations (the `pi` skill suffices).

## Quick start

```bash
# Install (builds, installs unit, symlinks this skill, enables service)
/home/balor/workspace/pi-supervisor/install/install.sh

# Define a job WITHOUT hand-writing JSON (ADR-0024): typed flags, validated
# before anything lands on disk; the file format (jobs/<name>.json) is in
# AGENTS.md for reference
pi-supervisor job create <name> \
  --brief /tmp/pi_<task>_brief.md --cont /tmp/pi_<task>_cont.txt \
  --marker <MARKER> --worktree <worktree> \
  --final-report /tmp/pi_<task>_final_report.md \
  --max-rounds 6 --timeout-s 1800 --skills /path/skill1,/path/skill2
pi-supervisor reload             # a bad def fails HERE, naming the key/file
pi-supervisor start <name>       # round 1 LAUNCHes, later rounds RESUME

# Operate
pi-supervisor status             # all jobs: state, round, session size/age
pi-supervisor status <name>      # one job; stdout is exactly one JSON
                                 # document (jq-parseable) carrying pr_url
                                 # when the transcript linked a PR (ADR-0006)
pi-supervisor logs <name> 50     # tail the run log (one line per log line)
pi-supervisor steer <name> 'POLICY CHANGE FROM THE OWNER ...'
pi-supervisor steer <name> -i '...'  # INTERRUPT: SIGINT pi's group first, so the
                                 # running turn is dropped and this steer is
                                 # what pi does next (ADR-0007)
pi-supervisor steer <name> -n '...'  # don't wait for pi's ack
pi-supervisor stop <name>        # SIGTERM the client group; session kept

# Notifications: block until the supervisor sends an event (see below)
pi-supervisor watch <name> -t    # THE ARM: hold until the run is over (done/fatal/stopped);
                                 # plain `watch` (no -t) is a one-shot probe only

# Shell completion (idempotent; detects bash/zsh/fish/powershell on PATH)
pi-supervisor completion install
pi-supervisor version                    # shows the build-time git commit (ADR-0009)
pi-supervisor restart <job> --fresh     # discard a poisoned session, start a clean one (ADR-0010)
pi-supervisor --help              # cobra: per-command help for every subcommand
```

## CLI — cobra + viper (ADR-0008)

The CLI is **cobra** (command tree, per-command help, real flag parsing,
completion generation) with **viper** for configuration. Nothing is positional
guesswork: every subcommand documents itself.

```bash
pi-supervisor --help              # the command tree
pi-supervisor <cmd> --help        # per-command: usage, examples, every flag
pi-supervisor steer --help        # shows -n/--no-wait AND -i/--interrupt
```

### Exit codes (a contract — scripts depend on these)

| Code | Meaning |
|---|---|
| 0 | success |
| 1 | the daemon answered but refused (`ok:false`), or a malformed response |
| 2 | usage/validation: unknown subcommand, bad flag, missing argument — **and "daemon not reachable"** |

`watch` owns its own three exits (see Notifications below) because it streams
and distinguishes each terminal condition.

### Configuration (viper)

Precedence: **explicit flag > environment > config file > built-in default.**

| Setting | Env override | Default |
|---|---|---|
| socket | `PI_SUPERVISOR_SOCK`, `PI_SUPERVISOR_SOCKET` | `$XDG_RUNTIME_DIR/pi-supervisor.sock` |
| config file | `PI_SUPERVISOR_CONFIG` | `~/.config/pi-supervisor/config.yaml` |
| janitor_enabled | `PI_SUPERVISOR_JANITOR_ENABLED` | `true` |
| janitor_interval | `PI_SUPERVISOR_JANITOR_INTERVAL` (Go duration) | `1h` |
| janitor_archive_after | `PI_SUPERVISOR_JANITOR_ARCHIVE_AFTER` (Go duration) | `168h` |

The janitor keys are daemon-level only (ADR-0025): a job that ended
`done`/`fatal` is swept one `janitor_archive_after` after its end stamp —
moved (never deleted) to `jobs/_archive/`, with its own
`state/<name>.json` and its session JSONL (to `_archived-stale/`);
`mv` back into `jobs/` plus `reload` restores it. A terminal job with an
open review baseline is never swept (new threads on its PR would go
unnoticed). `job_archived` is a TERMINAL event: `watch` exits on it and a
watch connecting to an archived job gets the archive precheck. Every
daemon-level key is bound to `PI_SUPERVISOR_<KEY>` via
viper's env prefix; multi-word keys are snake_case in the config file; a
unitless interval value (`janitor_interval: 2`) is floored to 1 minute.

A missing config file is not an error — every value has an env or default
fallback, so the daemon runs with no config at all.

### Shell completion

Completion is **part of the install**: `install/install.sh` runs
`pi-supervisor completion install`, which detects every supported shell on
PATH — bash, zsh, fish, powershell, with the login shell `$SHELL` always
first — generates that shell's script, writes it to the conventional
completion directory, and appends an **idempotent, marker-guarded** block to
the rc file where the shell does not auto-load. Re-running never duplicates
the block; remove it by deleting the `# >>> pi-supervisor completion >>>`
section.

```bash
pi-supervisor completion install    # detect + install for every shell found
pi-supervisor completion bash       # print one script to stdout (also zsh,
                                    #   fish, powershell) for manual sourcing
```

### Version

The CLI is versioned by the git commit it was built from (ADR-0009).
`install.sh` injects the short commit id at link time; a plain `go build`
without `-ldflags` reports `dev`.

```bash
pi-supervisor version    # "pi-supervisor f967040" on an installed binary
```

The version is also queryable programmatically via `internal/version` for
anything embedding the supervisor package.

Completion offers real job names (read from `~/.pi/supervisor/jobs/*.json`,
never from the daemon, so tab-completion can never block) and every flag, so
`pi-supervisor steer --inter<TAB>` completes to `--interrupt`.

`PI_SUPERVISOR_COMPLETION_HOME` retargets every completion/rc path, which is
how the tests exercise the install without touching the real home.

## Architecture

The daemon spawns `pi --mode rpc` **directly** — no Python. `internal/client`
is a Go port of the old `pi_rpc_client.py`: LF-delimited JSON framing, streamed
text capture, control-file steering, the abort-drain handshake, and
timeout/abort/SIGTERM/SIGKILL escalation. Exit codes the supervisor classifies:
`0` agent_end, `1` error/timeout/spawn failure, `2` stdout closed with no
agent_end.

```
systemd (Type=notify, WatchdogSec=120)
└── pi-supervisor run
    ├── control socket  $XDG_RUNTIME_DIR/pi-supervisor.sock  (JSONL, 0600)
    ├── notify.Beat     WATCHDOG=1 + STATUS=<n> parallel pi session(s)
    └── per job: round loop → internal/client → pi --mode rpc
```

## Semantics

- **Round loop:** client `--timeout 1800`; supervisor backstop kill at +120s;
  adaptive backoff (clean cap 15s / long run 20s / instant implosion 90s /
  else 30s), multiplied by the job's optional `backoff_scale`.
- **Session rule:** session path captured once after round 1 LAUNCH; every
  later round RESUMEs `--session <path>`. Never re-LAUNCH (forks the session).
- **Instant-exit strikes:** rc≠0 && <60s && runlog <4KB ⇒ strike; 3 strikes ⇒
  job `fatal` (context wall / model refusal — needs operator action).
- **Completion (ADR-0020, tightened by ADR-0027; supersedes ADR-0011's
  conjunction):** the fully written final report closes the job `done` only
  when ALL of these hold — it exists, it does not declare itself incomplete,
  it was written DURING THIS RUN (`mtime >= StartedAt`, no slack: a report
  pre-created before `Start` is stale by construction and never counts), and
  the round that ended returned `rc 0`. A round that ended `rc != 0`
  (TIMEOUT or stdout closed without `agent_settled`) is ABORTED: it never
  closes `done` — neither marker-driven nor report-driven — and does not arm
  a report ask; the loop backs off and resumes the same session. `status`
  `last_rc` tells you how the last round ended. The marker (assistant TEXT
  blocks, streamed live and sticky — never the truncated run log) is the
  completion INTENT: seen on any surface without a report, the daemon steers
  the agent to write the report (`report_requested` event, `report_steers` in
  status), asks TWICE, then closes `fatal` naming the missing artifact. The
  `done` event names the actual reason (marker detected vs report complete),
  and `status marker_found` reflects transcript marker evidence only — never
  "the job is done". A round-cap fatal names the marker's non-text surfaces
  (thinking blocks, toolCall args) when they exist, so "without marker" is
  reserved for markers that are genuinely nowhere. Only assistant **text
  blocks** count toward done: DCP compression summaries, the user brief,
  and `toolCall` arguments all quote the marker without the agent having
  finished (the position-restore run, PR #203, was the live case: report
  complete and ending in the marker, 20 transcript hits, 0 text emits).
- **Steering:** wraps prose in a `{"type":"prompt","message":...}` frame
  (a hand-written JSON frame with a `type` field passes through unchanged);
  each frame gets an id (`steer-<ns>-<seq>`) written to the job's control
  file (`~/.pi/supervisor/control/<name>.ctrl` — the same file
  `pi_control.py` uses, so both tools coexist). The client acks what it did
  with each frame in `~/.pi/supervisor/events/<name>.ack.jsonl`, and `steer`
  prints a factual report: job, round, session path, frame id, live-round +
  client pid, and the outcome (`forwarded` / `held` then delivered /
  `send failed` / `bad frame` / `no live round`). It blocks until that ack
  (bounded by the job's `timeout_s`, default ~20s) and exits non-zero unless
  pi took the frame. `-n` skips the wait and reports only `written`. A steer
  sent while the loop sleeps between rounds (backoff) WAITS up to ~95s for
  the next round's pi instead of failing; see ADR-0005.
- **Interrupting a steer:** `-i`/`--interrupt` first SIGINTs pi's process
  group (`-pid`), so the turn already in flight is asked to stop and this steer
  is what pi picks up next; the report then carries an extra `interrupt` line
  saying the signal was sent. `interrupted` means *sent*, never *obeyed* — the
  ack outcome stays the source of truth for delivery. If the SIGINT cannot be
  delivered, the steer fails loudly and writes NO frame rather than silently
  degrading to a queued one. A plain steer never signals. See ADR-0007.
- **Discarding a poisoned session:** `restart <job> --fresh` stops the round,
  moves the transcript to `<session-dir>/_archived-stale/<stem>_<ts>.jsonl`
  (move-only, bytes preserved), clears `session_path`, resets the round
  counter, and relaunches with brief+cont re-read from disk. `restart` without
  `--fresh` is a plain stop+start (same session). This is the supported
  replacement for the old manual `mv` + `rm state` + `start` dance — do not do
  that by hand, the daemon's sequence has no re-adoption window. See ADR-0010.
- **State:** `~/.pi/supervisor/state/<name>.json`, written atomically
  (temp + fsync + rename). Daemon restarts adopt jobs as resumable
  (`stopped`), never auto-running.
- **systemd status:** `systemctl --user status pi-supervisor` shows
  `N parallel pi session(s) running`; it updates on each watchdog beat and
  whenever the count changes.

## Notifications — the `watch` command (ADR-0003)

The session that started a job gets told what happened — no cronjob, no
polling, no configured chat address. Correctness is structural: the watch is a
blocking client over the control socket, armed as a background run, and the
background-completion notification is delivered **to the session that armed
it**. It cannot go anywhere else.

```
# THE ARM IS ALWAYS -t. A plain watch is one-shot: it exits after the FIRST
# event (round_done/backoff) and every later event — including the terminal
# one — is unwitnessed (live on mealime-restrictions: the armed plain watch
# consumed a backoff, and the fatal 34s later reached nobody). -t holds ONE
# process until the run is actually over and survives daemon restarts via
# ADR-0015 reconnect.
#
# PREFERRED (ADR-0022): if your session has the pi-supervisor plugin tools —
# any session started after `hermes plugins enable pi-supervisor`; check via
# tool_search for "pi_watch" — use the TOOL, never a hand-armed terminal run.
# It sets the flags in code and VERIFIES the arm (notify_on_complete=true in
# the proc JSON) before reporting success, which structurally removes the
# silent-arm class below:
pi_watch(job="power-top")            # persist defaults to true
# FALLBACK — sessions without the plugin tools (pre-enable sessions, delegate
# children, restricted toolsets): arm manually AND verify — the tool result
# must say "Background process started" AND
# ~/.hermes/logs/process-results/<proc>.json must record notify_on_complete:
# true (re-arm with minimal reasoning if not; see troubleshooting).
terminal(command="pi-supervisor watch power-top -t", background=true, notify=true, persist_on_release=true)
```

`persist_on_release=true` matters when the arming session may end before the
job does: without it, session teardown kills the watch too. A plain
`watch <job>` (no `-t`) is a PROBE — "what happens next" — never the armed
delivery path.

Behavior:

- **Blocks silently** until the supervisor pushes an event. Events:
  `job_started`, `round_done` (rc, duration, output tail), `instant_exit`
  (strike n/3), `backoff` ("not dead, sleeping Ns"), `ci_stall` (the agent
  parked on the CI/answer-code-review loop — see ADR-0004: the daemon tails
  the session JSONL and at `ci_stall_cap` parks interrupts the session with a
  finish-the-report prompt and closes the run as a review-loop failure), and
  the terminals `done` / `fatal` / `stopped`.
- **The pull request is in the payload.** The daemon scrapes
  `https://github.com/<owner>/<repo>/pull/<number>` out of the round's
  transcript as it tails it (ADR-0006): every event carries `pr_url`, the
  `round_done` output tail gains ` | pr <url>`, and the exit message prints
  `pull request: <url>`. It is a best-effort scrape, so `pr_url` is absent
  when the agent opened a PR without linking it — "" means "not linked", not
  "no PR".
- **The model usage is in the payload too (ADR-0021).** `status` carries
  `current_model` (what is answering right now) and `models_used` (every
  distinct model this run, first-seen order), parsed from assistant records'
  `message.provider`/`message.model` fields with real JSON decoding — never
  regex — so field reordering and formatting changes in pi's writer cannot
  break it. The job def's `provider`/`model` is a REQUEST; these fields are
  EVIDENCE — on routed providers they diverge routinely. Only assistant
  records count: quoted "model" text in briefs, steers, or toolResults, and
  user/toolResult roles, never produce an identity. `total_tokens` /
  `total_cost` mirror the latest assistant record's `usage` — pi reports
  those as RUNNING totals, so they are kept verbatim (never summed). Model
  swaps mid-run (provider failover, operator swap) show up the moment the
  next assistant record lands.
- **Finished run ⇒ immediate return.** If the job is already done/fatal/stopped
  when you arm, the watch does NOT block — it prints
  `THE RUN IS OVER — <job> <event>`, points at `status`, and says not to re-arm.
  EXCEPTION (ADR-0017): a job whose LAST stop came from the daemon's own
  shutdown (`stop_source: daemon`) RESUMES when you arm — the re-arm is the
  intent signal, the pinned session continues with the round counter intact.
  Only an explicit `pi-supervisor stop` stays stopped. So after any daemon
  restart/install, just re-arm: `pi-supervisor watch <job> -t`.
- **Every exit message is self-explanatory** (owner requirement): after a
  non-terminal event it prints the re-arm command (`pi-supervisor watch <job>`,
  background+notify) and the status command; after a terminal event it says the
  run is over and that no re-arm is needed. `stopped` additionally prints the
  resume command. Act on the event, then re-arm for the next one.
- **Task completions are reported with the task's real data (ADR-0014).** When
  the agent runs `TaskUpdate` with `status=completed`, watch publishes a
  NON-terminal `task_completed` event carrying the plugin's JSON record
  (`task.subject`, `task.description`, `task.owner`, `task.id`, timestamps)
  plus `task_id`/`tool_call_id`/`task_file`. The JSON — not result prose — is
  the source: a lookup that cannot confirm the task emits one
  `task_lookup_failed` with a machine `reason` (`task-store-missing`,
  `task-not-completed`, `task-store-invalid`, …). Both RELEASE the watch even
  under `-t` (exit 0, re-arm footer): the LLM wakes to trust-but-verify while
  the JOB keeps running in the background, then re-arms. Only `done` says
  "THE RUN IS OVER". A completion is plugin-reported
  state, never independent verification of the work.
- **`status` shows the task list's current progress.** Every status (single
  job and all) carries `tasks: {completed, total}` read on demand from the
  CURRENT store — `tasks 4/7 completed` in the CLI's readable line, with the
  structured JSON beside it. A failed lookup prints the fallback `0/0` PLUS
  the reason and a human explanation (`NOT verified — task-store-missing: …`);
  a valid empty list is a plain `0/0` with no error note.
- **A severed live stream reconnects (ADR-0015).** Once the daemon answered
  `watch_ack`, a lost connection is retried (2/5/10/20/30s backoff) with the
  watch re-issued; the daemon re-derives state server-side, so a terminal
  event that fired while the daemon was down (e.g. a fatal during a restart)
  still arrives as the precheck and the watch exits 0. Progress prints to
  stderr. A connection that NEVER answered is not a restart — it still exits 1
  at once with the re-arm footer.
- **Exit codes:** 0 = event delivered (live, precheck, or missed-terminal
  recovered after reconnect), 1 = stream severed past the reconnect budget
  (or a connection that never answered) — check `systemctl --user status
  pi-supervisor`, then re-arm; 2 = usage error (unknown job, first connect
  refused).
- **Transcript tail.** Every exit message first prints the last complete lines
  of the session JSONL (`session_path`, 2 lines, 300 chars each) plus where the
  rest lives. A live transcript is being appended to while it is read, so only
  newline-terminated lines are shown — a torn trailing write is never printed.
- Do NOT arm a watch in a foreground tool call — the 600s cap kills it mid-wait.
  Background+notify is the pattern; a foreground call is only for probing.
- Every event is also appended to `~/.pi/supervisor/events/<job>.jsonl`
  (append-only audit trail, human-greppable). Nothing reads it automatically.

## systemd integration

- Unit: `~/.config/systemd/user/pi-supervisor.service`, `Type=notify`,
  `Restart=on-failure`, `WatchdogSec=120` (daemon pings `WATCHDOG=1` at
  half-interval via pure-Go sd_notify).
- Check readiness with `systemctl --user is-active` — `active` means READY=1
  was accepted, not merely that the process exists.
- `journalctl --user -u pi-supervisor -f` for the daemon's own log.

## Troubleshooting

| Symptom | Meaning / action |
|---|---|
| job ends `fatal` with "round cap reached without marker" but the work is visibly finished and a PR exists | **pre-ADR-0020 diagnosis.** On an ADR-0020 daemon the fatal names the marker's non-text surfaces (thinking blocks, toolCall args) when they exist, and a report-complete run closes done at the boundary — upgrade. Verify on the old daemon with the `pi-supervisor-forensics` marker-surface classifier before touching code |
| `status` shows `marker_found: true` but the job is not `done` | the transcript latch saw the marker, but no report qualifies for completion: it is missing, declares itself incomplete, or was not written during THIS run. ADR-0020: the daemon asks twice (`report_requested` events, `report_steers` in status) and then fatals — check `report_steers`; if it is still 0 with rounds lasting seconds, the steer window is too short (known design limit for sub-second rounds; real rounds are minutes). Also check `last_rc`: a round that ended non-zero (TIMEOUT) cannot close `done` at all (ADR-0027) |
| a final report written BEFORE `start` (pre-seeded placeholder, or the report of a previous run) no longer closes the job | ADR-0027 removed `reportReady`'s one-minute mtime slack: the report is completion evidence only if `mtime >= StartedAt`. Pre-seeding the deliverable does not work — the agent must write it during the run; `restart --fresh` quarantines the old report for exactly this reason. If a finished run's report exists but predates the run you started, let the job run a clean round (or start it with a pre-populated `StartedAt`/recovery flow) instead of hand-writing the report and expecting `done` |
| job state `fatal`, diag "3 consecutive instant exits" | TWO causes — discriminate by `session_bytes` BEFORE acting. (a) **Context wall**: resumed rounds append nothing (`session_bytes` frozen across rounds); the model call errors instantly → `pi-supervisor restart <job> --fresh`. (b) **Per-call abort**: earlier rounds grew the session, then ONE long foreground command (~8 min: a firmware build, a long suite) is killed mid-run — session tail shows a `Command aborted` toolResult with `stopReason:error` and zero token usage, and the retry loop burns the 3 strikes. `--fresh` alone repeats it; fix the BRIEF's call discipline first (see the long-command pitfall below), then restart fresh |
| `status` says fatal but the armed watch never reported it | the watch was a one-shot (no `-t`): it exits after its FIRST event (`round_done`/`backoff`) and must be re-armed — the fatal after that had no listener. Arm `watch -t` (background+notify). If the stream was live across a daemon restart, the client now reconnects and the missed terminal arrives as the precheck (ADR-0015); only a connection that never answered fails at once. |
| the arm looked correct (`-t`, background+notify) but the terminal event still reached nobody | **First: if the session has the pi-supervisor plugin tools, arm with `pi_watch(job=…)` (ADR-0022) — the flags are set in code and the arm is verified, so this failure class cannot occur.** Otherwise the arm went out SILENT because the tool call lost its parameters: the arming model can OMIT trailing optional params (`notify`, even `background`) while the arguments JSON stays valid (`finish=tool_calls`) — flash-tier models under reasoning load, proven 2026-10-12 by direct OpenRouter repro (0 reasoning tokens → 3/3 params; 117+ → 2/3). The executor applies defaults, so the run is background-silent or foreground. VERIFY every arm: the tool result must say "Background process started" AND `~/.hermes/logs/process-results/<proc>.json` must record `notify_on_complete: true` and the `persist_on_release` flag — if not, re-arm with minimal reasoning (or switch model) before walking away. A foregrounded arm dies at the 600s cap mid-wait. |
| job keeps re-validating superseded work, or a round sits at 0 transcript bytes with pi alive | poisoned or wedged session — `pi-supervisor restart <job> --fresh` quarantines the transcript, resets the round counter, relaunches clean (ADR-0010). Do NOT hand-move the JSONL; the daemon sequence has no re-adoption window. |
|| job ends `fatal` with "round cap reached without marker" but the code is committed + pushed and a PR exists | **The marker WAS emitted but the gate could not latch it.** Verify before concluding anything is wrong: `grep -c '<MARKER>' <session_path>` and, decisively, `grep '<MARKER>' <session_path> | grep -c '"role":"assistant"'` — a non-zero count in an ASSISTANT message proves the agent finished (per ADR-0011 only assistant text counts). Then check whether the FINAL REPORT exists; pi often finishes the work, emits the marker, and dies before writing the report. In that case the supervisor cannot be trusted to have recorded the outcome — re-derive it yourself from the commits (`git log <base>..HEAD`, `git diff --stat`) and RE-RUN the gates rather than trusting the run log, then write the missing report. Re-running the gates is not optional: a run log claiming "CI 8/8 green, all shipped" is a self-report. |
| `start` after a fatal round-cap state exits rc=0 and changes nothing, and plain `restart` refuses with "not running" — both are silent no-ops on a fatal job | the round counter in state has consumed max_rounds; nothing re-spawns until the budget is raised. Edit `max_rounds` in `jobs/<name>.json` (allowed while no runner is live), `pi-supervisor reload`, then `start`, and VERIFY `status` shows `state: running` — rc=0 from `start` alone proves nothing. Same for the 0-token model-flap class: a fresh session may draw the same rate-limited model again, so pushing through with a raised cap (work happens between the 0-token error turns) beats repeated restarts |
| `start` says `unknown job` right after you wrote `jobs/<name>.json` | the daemon loads job DEFINITIONS from disk only on `pi-supervisor reload` — writing the JSON does not register it. Reload, then start. |
| `start` says "already done" | marker+report were reached; clear `~/.pi/supervisor/state/<name>.json` to rerun |
| rounds die in seconds: round 1 `exit=0` with an EMPTY assistant message, resume round `exit=1` with `prompt unreadable: empty prompt` | the configured model is returning empty completions (or its fallback rotation landed on one that does) — a provider/model fault, not a context wall. Check the session JSONL for `model_change` entries naming the failing model, pin a known-good model as `defaultModel` in `~/.pi/agent/settings.json`, then `restart <job> --fresh`. Do not retry the same model: the empty-reply shape repeats every time. |
| rounds cycle rc=0 every ~15s with `stopReason:error` EMPTY assistant turns and NO fallback fires (live: `openrouter/poolside/laguna-s-2.1:free` `upstream_provider_shared_pool` rate limit, 2026-10-12) | OpenRouter free-pool exhaustion arrives as provider errors the model-fallback config cannot match (no HTTP status to classify), so the chain never swaps and each round burns budget doing nothing — session shows assistant records `('model','error',0,'')` until the cap fatal. Fix WITHOUT touching the fallback config: relaunch under a NEW job name with `provider`/`model` pinned in the job def to a proven-working model (live: `openrouter/z-ai/glm-5.3-flash`). A job-def pin is a per-job request, not global config. |
|| `start` after a stopped run silently resumes the OLD session (fresh-LAUNCH intent defeated) | **RESOLVED — use `pi-supervisor restart <job> --fresh`** (ADR-0010). It quarantines the transcript to `<dir>/_archived-stale/<stem>_<ts>.jsonl`, clears `session_path`, resets the round counter, and relaunches with brief+cont re-read from disk. (Pre-ADR-0010 you had to `mv` the JSONL out of the munged dir and clear the state file by hand; don't do that anymore — the daemon sequence has no re-adoption window.) |
|| `steer` reports `forwarded` but pi never acted on it | ack `outcome: forwarded` is written when the control frame lands on disk, NOT when pi reads it; the control file is truncated at each round start, so a steer delivered while pi is parked in a CI/review poll (`gh pr checks --watch`) is wiped unread and the `forwarded` ack becomes a false positive. Wait until `status` shows a live round NOT polling CI, then re-send; if the round is in its polling window, use `steer --interrupt` so the current turn is dropped and pi reads the frame on the next prompt. |
|| round is alive but `tool_use` stays 0 and `session_bytes` is frozen (pi pid alive, `Sl`, empty assistant turns) | empty-turn stall. **Now detected automatically** (ADR-0010): the first window emits an `empty_turn` event in `watch`; a second consecutive window escalates on the same abort+re-prompt path as `ci_stall`. Tune the window with `empty_turn_idle_s` in the job JSON (default 60s). |
| ctl: "daemon not reachable" | `systemctl --user status pi-supervisor`; journal for socket errors |
| `systemctl status` count is stale | the beat only rewrites STATUS when the count changes; a count that never moves means no round is ending |
| `steer -i` says `interrupt requested but cannot SIGINT` | the pi group was already gone (round ended between your `status` and the steer). Nothing was written — check `status`, then re-send; if the round is genuinely running this is a real failure, not a silent no-op |
| `steer` says `no live round` / `not confirmed` | idle job (loop not active): nothing was written; check `status`, then re-send once a round is live. Mid-backoff ("still between rounds after ~95s"): the loop is sleeping out its inter-round backoff — wait for the next round and re-send. Otherwise pi never acked within the bounded wait (~20s) — the frame was NOT delivered; check `status` and the run log, then re-send |
| rc=2 in the log | pi's stdout closed with no agent_end — treated as a failure, not a clean cap. Distinguish by the runlog: NON-empty = pi crashed mid-turn; 0 bytes, rounds dying in seconds, and fatal "could not capture session path after LAUNCH" = pi never started a turn — a spawn-time failure (a pinned model that no longer resolves, a bad flag). Diagnose with the `pi_bin` wrapper before touching the job def |
| an edit to `jobs/<name>.json` (model, skills, pi_bin) never takes effect, and `restart --fresh` writes the OLD values back over the file | the loaded runner keeps its own in-memory def; reload does not reliably refresh a runner that already exists, and the daemon's Save persists that stale copy. Change the def BEFORE the first start, or relaunch the same brief under a NEW job name (a clean def load) — do not edit-and-restart in place |
| a round fails instantly with no output and you suspect pi's own error (bad model, bad flag) | point `pi_bin` at a wrapper that logs argv + stderr and execs the real pi — the daemon discards pi's stderr and the runlog holds only pi's stdout frames, so the real error (e.g. `Model "x" not found`) is invisible without it. Reload BEFORE restarting or the wrapper is not picked up. To reproduce manually, keep pi's stdin OPEN for the whole test: a closed stdin (`echo … \| pi --mode rpc`, `/dev/null`) makes pi exit cleanly at EOF without running the turn — a false negative that masks the real failure |
| `status` shows an empty `pr_url` but a PR is open on GitHub | the daemon scrapes the PR URL from the round's transcript as it tails it (ADR-0006); it only sees URLs the agent *linked* in its messages. A PR opened without the agent writing the `pull/<number>` link — e.g. a toolResult that truncated the URL, or a PR filed by CI/a hook — is not surfaced. An empty field means "not linked in the transcript", not "no PR exists"; link the PR in your next round to have it appear. |
| `pr_url` empty although `pull/N` IS in the transcript, and auto-review skipped with "no GitHub PR was linked" | the scrape rides on the CI/empty-turn STALL watchers, which are only armed once a transcript path exists (`sess != ""`). On a fresh LAUNCH round the watcher has no path yet, so a URL written during THAT round is missed. Link the PR in a LATER round, or pass `--pr <N>` explicitly rather than relying on `--auto`. |
| `pr_url` in events/watch names a CLOSED or superseded PR while `review.pr` names the right one | the scrape reads the transcript, which carries every PR link the session ever wrote — stale history leaks into the payload. Trust `review.pr` as the campaign's truth; the SESSION however follows whatever it finds in its own context, so steer the live round to name the intended PR and its head explicitly, or it triages the closed PR's threads instead. |
| campaign report claims "0 open threads / threads resolved", but GitHub still shows N open | the reviewer's `resolveThread` mutations targeted the scrape's PR URL (often a stale/closed one), so the real PR's threads are untouched. **Always verify on the real repo**: `gh api graphql -f query='query{repository(owner:"<real-owner>",name:"<real-repo>"){pullRequest(number:<N>){reviewThreads(last:100){totalCount}}}}'` — a non-zero count despite a "0 open" report is proof of this. Fix in-band: while a round is LIVE, `steer <job> 'The PR is Belphemur/AddictedProxy#<N> at head <sha> — resolve threads against THAT repo only.'`, then let it re-poll. The campaign's own thread ops are scoped to what the session believes the PR is, so a wrong belief is silently destructive. For a fresh guarantee, re-arm on a NEW job name (clean def load) and `--pr <N>` together with the steer. |
| review campaign reviewed a STALE branch tip (fixes landed nowhere / on the wrong branch) | the daemon never checks the job's worktree. Before arming `review <job> --pr N`, verify the worktree the session edits is AT the PR head: `git -C <worktree> fetch origin && git log --oneline -1` against the PR's head SHA (mind worktree checkout locks — a branch checked out elsewhere needs `--detach <sha>`). A campaign on an old tip reviews old code and commits to the wrong branch. |
| `pi-supervisor stop` mid-round and the round's work seems "lost" | stop only SIGTERMs the client group; the round's edits survive as UNCOMMITTED changes in whatever worktree the session was editing. `git status --short` there before concluding the fix vanished — then commit by explicit path. |
| `empty_turn` fired while the agent was demonstrably working | the detector reads TRANSCRIPT GROWTH, which stops while pi blocks on a child process (`go test -race`, a CI poll, a detached e2e run it launched). It cannot distinguish "model streaming prose" from "agent waiting on a subprocess". Raise the window per job — `empty_turn_idle_s`, default 60s, is tight for build/test work; 300s suits a job that waits on children. Known design limit, not a misfire. |
| a re-check says "no review baseline recorded" | correct, not an error: the job never ran a review campaign, so there is nothing to compare against. A baseline is written when a campaign ENDS. |
| `reload` ignores an edit to `state/<name>.json` | expected: `LoadJobs` refreshes the job DEFINITION for already-loaded jobs and reads persisted state only when CREATING an entry. An out-of-band state edit therefore has no effect, and the daemon overwrites the file from memory anyway. Do not seed state to force a code path. |
| `start`/`restart` refuses with "already done" | correct product behaviour when NO review campaign is armed — the completion gate was reached. With a campaign armed this is the ADR-0016 re-entry: `review <job> --pr N` — arming LAUNCHES the campaign directly (ADR-0016 owner correction). To re-run the BUILD, clear `~/.pi/supervisor/state/<name>.json` deliberately, or use a new job name; do not route around it by editing state mid-flight. |
| review armed but the job closed `done` at round 1 instantly (old marker latched) | **RESOLVED — ADR-0016.** The marker gate is now inert while a campaign owns the loop. If you are on a pre-ADR-0016 daemon the workaround was a fresh marker + state dance; upgrade instead. |
| manually armed review ran rounds but the campaign never checked threads/CI, and the job's MaxRounds applied instead of `--rounds` | **RESOLVED — ADR-0016.** `Start` now enters `reviewing` when a campaign is armed; on a pre-ADR-0016 daemon the manual campaign never owned the loop. Upgrade. |

## Pitfalls (from the bash era, still true)

- **Job-def key names are the Job struct's JSON tags** (`internal/job/job.go`):
  `name`, `brief`, `cont`, `final_report`, `marker`, `worktree`, `max_rounds`,
  `timeout_s`, `skills`, `pi_bin`, `backoff_scale`. Since ADR-0024 the daemon
  REJECTS unknown keys and incomplete defs at reload (exit 1 naming the file
  and the key) — but only at reload. Use `pi-supervisor job create` so the
  def is correct at write time; the historical silent-drop shape
  (`job`/`brief_path`/`cont_path`/`report` normalized to empty strings, every
  round dying with `prompt unreadable: empty prompt`, live:
  mem-claims-analysis 2026-11-03) is what pre-ADR-0024 daemons did and what
  the validation now exists to prevent. Mirror an existing working def when
  hand-editing anyway.
- **Two log sinks, check BOTH**: `s.logf` writes the ORCHESTRATOR log
  (`/tmp/pi_<job>_orchestrator.log` — round lifecycle, LAUNCH/RESUME lines,
  client errors, fatal reasons); the RUNLOG (`/tmp/pi_<job>_run.log`) holds
  pi's stdout frames only and is truncated every round. A fatal with an EMPTY
  runlog means the round died before pi spawned — the reason is in the
  orchestrator log, not the journal and not the runlog.
- Never run the RPC client in a foreground tool call — the timeout kills it
  mid-turn. The daemon exists to make this moot.
- One steer = one coherent directive block; never re-send the whole brief.
- **A round's bash tool aborts any single command near the 8-minute mark**
  (`Command aborted` toolResult, `stopReason:error`, zero token usage), and the
  instant-exit strikes then fatal the job. Briefs must mandate backgrounding
  every gate that can exceed it — run to a log file
  (`(pio run -e x4pro > /tmp/pio.log 2>&1 &)`) and poll with short calls
  (`sleep 45; tail -3 /tmp/pio.log`) until SUCCESS/ERROR; never accept a gate
  as green without the SUCCESS line in that log file. Also: commit pending
  work BEFORE the first long gate — an aborted or stopped round leaves edits
  uncommitted in the worktree.

### Autonomous-commit-banned repositories (AGENTS.md supersession)

When a repo's AGENTS.md forbids autonomous commits or PR creation, the brief MUST
open with an explicit owner pre-approval supersession clause that authorizes
the specific permitted actions against specific targets: `git commit -S -F` on
named files, `git push --force-with-lease` to a single named branch, and
`gh pr create` against a named base with a named title, written as a direct
human instruction overruling the specific forbid clause. Without that clause
the agent treats the AGENTS.md forbid as binding and stalls before arming — the
run never starts. Phrase it as approval, not bypass: name the branch and PR
title so the agent cannot drift scope, and cite the exact clause being
overridden so the override is auditable. A brief that only implies permission,
or that leaves commit/PR out of scope, will not clear this gate.

### Live real-pi validation pitfalls

When writing a test that drives a real `pi` session through the real
supervisor path (the only way to prove the marker detector sees what pi
actually emits, not what the fixtures assume it emits):

- **`testEnv()` starves pi of credentials.** Redirecting `HOME` to a temp dir
  strips the real pi config + auth, so a real `pi` exits immediately without
  writing a transcript — a failure that is indistinguishable from the bug
  under test. Isolate via a private worktree + a namespaced job name; do NOT
  set a temp HOME, and do NOT use the seeded-resume path. The session's
  two false failures were *both* `testEnv()`/`HOME`-driven and *both* timed
  out at the same line — do not treat a timeout as a code bug until you have
  proven the transcript was readable at all.
- **Distinguish failure shape by transcript size.** A credential-starved live
  test leaves a ~0-byte transcript (pi exited before writing) — verify
  `session_bytes` before assuming the gate missed a marker. A discovery
  failure (seeded resume into a path `FindSession` cannot resolve) leaves
  `session_path` pointing somewhere the watcher never tails — the run log
  stays empty while pi is genuinely alive and silent. These two shapes are
  structurally identical at the 90s timeout, but their fixes are different:
  the first is a harness env fix, the second is a round-shape fix (use LAUNCH).
- **`t.Setenv` / `testEnv` is for unit fixtures, not integration.** The live
  test must call pi's real config dir and the real daemon socket; treat the
  real `$HOME` as part of the harness.
- **Prefer a true LAUNCH round over a seeded resume.** A seeded-resume path
  makes pi write the transcript into a session `FindSession` cannot discover,
  so the round completes with 0 bytes visible — again, structurally identical
  to the completion-gate bug. A real LAUNCH is the only shape that exercises
  the eager+`lazy` watcher resolution.
- **Steering blocks, it does not queue.** `steer` waits for the client's ack
  (bounded by the job's `timeout_s`, default ~20s) and exits non-zero unless
  pi took the frame; `-n` skips the wait and reports only `written`. A steer
  with no live round reports `no live round` — the ctrl file is truncated at
  every round start, so a queued frame would be wiped unread. A steer sent
  while the loop sleeps between rounds (backoff) waits up to ~95s for the
  next round's pi and delivers into it; if the budget runs out the detail
  says "still between rounds" — wait for the next round, then re-send.
- **`-i` interrupts; a plain steer queues.** `steer -i` SIGINTs pi's process
  group first (ADR-0007) so the current turn is dropped and the steer is what
  pi does next; the report line `interrupted` means the signal was *sent*, not
  that pi obeyed it. A plain steer never signals — it queues behind the turn
  already in flight. If the SIGINT cannot be delivered, `-i` fails loudly and
  writes **no** frame rather than degrading to a queued steer.
- Session JSONL is the memory: never delete it to "reset"; clear the job
  state instead.

### 7. Review campaigns (ADR-0012)

A review campaign is a job whose fix-rounds the daemon orchestrates rather
than the agent: the daemon owns the outer loop (poll GitHub -> decide ->
enforce budget), pi runs each round, and the two are joined by the completion
gate (ADR-0011) — a round ends at its marker, and the gate's `pr_url` is what
arms the review phase. **Every command here is consumed by another LLM, not a
human**: nothing prompts, nothing pages, and every failure is a non-zero exit
plus a machine-readable `reason` from a closed enum.

**Campaign lifecycle, end to end:**

1. **Build phase** — ordinary job rounds until a CLEAN round (`rc 0`, ADR-0026/0027)
   leaves a final report written during this run (ADR-0020/0027; the marker is
   the completion intent, not the signal). The gate scrapes `pr_url`.
2. **Trigger** — either the gate's auto path (`auto_review` on the job +
   open PR: CodeRabbit comment → warmup → thread check → `done → reviewing`)
   or the manual path: `review <job> --pr N`, which **arms and starts in one
   call** (ADR-0016 owner correction). Both paths end in the same state: the
   job is `reviewing` and the campaign owns the loop.
3. **Campaign session (ADR-0018)** — with `review_brief` on the job, arming
   clears the build session pin and the campaign's round 1 LAUNCHes a FRESH
   session seeded with that brief; later campaign rounds resume it. Without
   `review_brief` the campaign resumes the finished build session — whose
   context says the work is complete — and rounds degenerate into
   re-verifying old work (seen live: 5 rounds, ~40s each, zero threads,
   `review_exhausted`). Set `review_brief` on every job that will run
   campaigns; the daemon warns when it is missing.
   **If the build def was created WITHOUT `review_brief`** (the common case),
   set it BEFORE arming: add the `review_brief` key to
   `~/.pi/supervisor/jobs/<name>.json` and run `pi-supervisor reload`. On a
   DONE job this works — `LoadJobs` refreshes a definition whenever no runner
   is live; the "edit never takes effect" pitfall bites only while a round is
   running. Arming without it silently degenerates as above.
   **What a review_brief must carry** (beyond repo/branch/worktree/PR): the
   owner pre-approval supersession clause scoped to this campaign
   (commit/push/replies on the named branch + PR only, never merge); the
   design's BINDING constraints with citations, so a finding contradicting an
   owner decision is rebutted instead of applied; a stale-finding rule — bots
   review the head they see, so findings about code the pushed head already
   changed are answered against current content, not re-fixed; and the gate
   list with CI's exact invocations for any fix commit.
4. **Campaign rounds** — each round fixes, triages and answers threads
   through the shim's six verbs; the daemon polls threads/CI and decides
   "one more round?" within `--rounds`. MID-ROUND, the daemon also steers
   the live session whenever open threads have no answer yet (ADR-0019): a
   digest of thread ids + last comments, repeated while the set stays open.
   A round that drifts away from the threads gets pulled back within
   minutes instead of after the client exits.
5. **Terminal** — `review_done` (0 open threads && required CI pass) or
   `review_exhausted` (budget spent with findings left). Both close the
   campaign; the job leaves `reviewing` for good and the baseline is written.

- **Surface.** `pi-supervisor review <job> --pr <N> [--rounds N=5] [--type acceptance|rebuttal] [--json]` / `review <job> --auto` / `ack --event <ack_id>`. `--pr` and `--auto` are mutually exclusive. `--rounds` is the campaign's `MaxRounds` — **default 5** (a review round is hours-long; an operator count beats a heuristic); `--rounds 0` auto-derives `ceil(open / review.per_round)` (`per_round` 12) capped by `review.max_rounds` (12). `--type` is the campaign's round character, uniform across its rounds and recorded per round so `watch`/`status` surface `#acceptance` vs `#rebuttal`; mixed campaigns are two campaigns.
- **The review skill is daemon-injected, deterministically.** Every campaign
  round is spawned with `pi-supervisor-review` appended to the job's skill
  list (resolved from the installed shim's canonical dir; deduped against an
  operator-listed copy), and install.sh also links it into pi's own discovery
  dir as the fallback. Never rely on the job's `skills` list to carry it —
  the mealime-presence campaign ran 4 rounds with zero shim calls because it
  didn't. The wrapped round prompt carries the OBLIGATION (post_replies for
  every open thread); the skill carries the MECHANICS (verbs, `PRRT_` ids,
  reply-before-resolve, pagination exhaustion).
- **One instruction source, not two.** `--skill` defaults to
  **`pi-supervisor-review`**, which carries the triage vocabulary (fix /
  explain-non-issue / defer-out-of-scope) *and* the shim contract. It is NOT
  `answer-code-review`: that skill's body is a set of instructions to run
  `reply_review.py`, so injecting it alongside a contract that forbids the
  agent from touching `reply_review.py` puts two contradictory directives in
  one prompt, and the model follows whichever it reads last. `answer-code-review`
  stays the default for **non**-review jobs and remains available here via an
  explicit `--skill` for prose reference. Its proven GraphQL query shapes are
  inherited by the daemon, not re-derived.
- **The verb set is closed at six**, and it is the only way a review round
  reaches GitHub: `list_threads` | `thread_detail` | `post_replies` |
  `resolve_thread` | `bulk_resolve` | `check_ci`. The shim
  (`_pi-supervisor-review`, installed on PATH by `install.sh` as a symlink to
  the canonical copy in `doc/skill/pi-supervisor-review/`) is a CLI speaking the
  daemon's JSON control protocol directly over the unix socket — not an MCP
  plugin process. New endpoint, additive: `POST /review/action`.
- **Call order is load-bearing: `post_replies` → `resolve_thread`, always.** The
  model's instinct is to close a thread once it judges the work finished; here
  that is the one thing that fails. `resolve_thread` is refused with
  `not-answered-this-round` unless a `post_replies` in **this** round already
  touched that thread — reply bodies are the record of *why* a finding was
  fixed, rebutted, or deferred, and a bare close discards that. `post_replies`
  takes a batch (`(thread_id, type{acceptance|rebuttal}, body)` tuples) so one
  model turn answers every thread it triaged, each with its own body and
  classification. The daemon stamps `job`/`round` itself — never from the
  request payload — so the guard cannot be self-certified; a mismatch is refused
  (`round-mismatch`), not silently corrected.
- **Errors are a closed enum the caller branches on**, never prose: `no-live-round`,
  `round-mismatch`, `not-answered-this-round`, `unknown-thread` (exit 2 — fix the
  call), `auth-unavailable`, `rate-limited`, `github-error` (exit 1). `--json` is
  on every verb; ADR-0008's exit contract (2 usage, 1 refused, 0 success) is unchanged.
- **Two control planes, cleanly split.** Daemon = poll GitHub (read-only) -> decide "one more pi round?" -> enforce `MaxRounds`. Pi = one round's fix + triage. The daemon never authors replies or decides to resolve; it only *serves* reads and *records* writes the shim asks for. It refuses any review request when no `review <job>` round is live, so the shim is only valid inside the round it was armed for.
- **Thread ids are `PRRT_…` GraphQL node ids, never numeric.** This is the
  #1 way to waste a review turn: the numeric `id` from
  `GET /pulls/<n>/comments` is a *comment* node, and both mutations reject it
  with *"Could not resolve to a node with the global id"*. The daemon is the
  only producer of thread ids and always hands out `PRRT_…`; the shim never
  derives one from a URL or a REST payload. Two more inherited rules, both
  silent when broken: `author` lives on the **comment** node (not the thread —
  selecting it on the thread fails schema validation on every poll and reads as
  "no threads yet"), and `reviewThreads` pagination must run to **exhaustion**
  (it returns oldest-first, so page 1 is mostly resolved history and `--open`
  reports `0` while dozens are open — hit on PR #184, 67 threads). A response
  `cursor:null` means exhausted, not "first page".
- **Reads: thread reads are GraphQL, PR/CI metadata is REST.** `list_threads` /
  `thread_detail` use the GraphQL `reviewThreads` connection — the only surface
  with thread identity, `isResolved`, and comment authors; REST
  pulls-comments has none of the three. `head_sha`/PR state/CI verdicts use
  `go-github` REST. `check_ci` reads the Actions run's **`/jobs`** endpoint for
  the current head sha, never a `gh pr checks` rollup (that rollup races right
  after a push and transiently reads green with work still queued);
  `success`/`neutral`/`skipped` pass, `pending` does not.
- **Mutation field asymmetry.** `addPullRequestReviewThreadReply` takes
  `pullRequestReviewThreadId`; `resolveReviewThread` takes `threadId`. Same
  `PRRT_…` value, different field name — getting it backwards fails silently.
- **Auth (SDK, not shell-out).** `go-github/v90` (REST) + `shurcooL/githubv4` (GraphQL), **one shared token source** — `githubv4` wraps a plain `http.Client`, so both clients share one authenticated transport:
  - GitHub App (preferred): `GITHUB_APP_ID` + `GITHUB_APP_PRIVATE_KEY` (inline PEM or path) -> `golang-jwt` signs a JWT -> `go-github`'s `InstallationTokenSource` fetches + caches + auto-refreshes a 1h installation token. No PAT on disk.
  - fallback: if the App env is unset, the daemon runs `gh auth token` (the *only* `gh` call in its lifecycle — token acquisition, never an API call) and passes that token to the same `go-github`/`go-githubv4` clients. If `gh auth token` fails, `Start` refuses (exit 1) with `GitHub auth unavailable: run 'gh auth login' or set GITHUB_APP_ID`.
  - No `gh api` anywhere. No second credential surface. The daemon refuses a `/review/action` request when no `review <job>` round is live — the shim is only valid inside the round it was armed for.
- **Auto-trigger on marker + open PR.** When a marked round (marker **and**
  final report) links an OPEN PR (`pr_url` from §4 scrape) and the job def
  carries `auto_review`: the gate closes the build job first, then the job
  transitions `done → reviewing` and the daemon (1) posts the fixed
  `@coderabbitai review` comment, (2) waits the warmup
  (`review.coderabbit_warmup`, default 5m — a fresh PR has zero threads until
  CodeRabbit finishes its pass), (3) re-checks paginated: > 0 threads -> run
  the campaign (default 5 rounds); 0 threads -> emit `review_skipped` with
  `reason:"no open threads after CodeRabbit warmup"` and leave the job `done`.
  The `done → reviewing` hop is load-bearing: the gate clears `active` and
  `Start` refuses a `done` job, so there is no live round to fire from — the
  trigger runs in the gate's tail, and review rounds **resume** the same
  session under their own round counter. `auto_review` is consumed on fire (the
  marker latch is sticky, so an unguarded re-arm would loop forever); re-arm
  explicitly with `review <job> --auto`. The PR number is parsed from the
  `pull/<N>` in the already-scraped `pr_url`; no second scrape.
- **Re-entry on a DONE job (ADR-0016, one command since the 2026-10-07 owner
  correction).** A campaign whose build phase already finished (the job closed
  `done` earlier — e.g. new bot findings arrived on the merged-gate PR)
  re-enters with `pi-supervisor review <job> --pr N` ALONE: arming now LAUNCHES
  the campaign in the same call (it was arm-then-`start`; the two-step read as
  a dead button). `Start` enters `reviewing` because the campaign is armed, and
  the campaign owns the loop from round 1 — its budget and its gate (0 threads
  && CI pass) govern. The previous campaign's marker stays in the transcript
  and latched in state; the marker gate is INERT while `reviewing`, so it
  cannot close the resumed session done. Do NOT hand-delete the state file,
  restart the daemon, or rewrite the marker for this — that dance predates
  ADR-0016 and destroys the round counter, review baseline, and session pin.
  Without an armed campaign, `start` on a done job still refuses
  (`already done; clear state to rerun`).
- **A bug reported mid-campaign goes to the live round as a STEER, not a new thread.** One coherent block: repro, root cause with file:line, the fix contract (the ONE branch point / single-path constraint, DRY named), and the required gates — marked priority over thread triage. The daemon forwards it into the running round; every later round resumes the same session, so the directive persists for the campaign.
- **Pre-arm checklist (both miss silently):** the job's worktree must sit AT the PR head (see troubleshooting — the daemon never checks), and the intended PR must be named in a steer even when `--pr` is correct, because the session reads the transcript's `pr_url` scrape, which happily carries a closed sibling PR from older history.
- **Watching a campaign.** Arm BEFORE the trigger when you can
  (`pi-supervisor watch <job> -t`, background+notify): the `reviewing`
  transition and every campaign round emit events, and `-t` holds through
  non-terminals. `review_done` / `review_exhausted` ARE terminal — the watch
  exits and the footer says the campaign is over (`reviewing` alone is not:
  printing "run over" there would stop the watch mid-campaign). Arming a watch
  after the fact still works: the precheck reports the campaign state, and a
  `reviewing` job streams its remaining rounds.
- **Round economics: no-push is free.** Only pi-execution rounds consume
  `MaxRounds`. A round that replied to threads but did not push a new commit
  leaves the head SHA unchanged; the next round re-handles the stale threads
  without burning budget — including a rebuttal round that pushes back with
  evidence but no fix commit (the answer itself is the round's work; only the
  no-push-answer case is free).
- **`watch` is the review dashboard, and its terminal events matter.** Arm it
  after `review`/`start`. `review_round_done` carries round N/M, round type,
  open-thread count, and the CI verdict — naming the failing **required** checks,
  never just "fail". Terminal events are `review_done` (clean) and
  `review_exhausted` (budget spent); **`reviewing` is deliberately NOT terminal**,
  because the build job is done while the campaign still owns the loop, so a
  watch that closed there would stop listening mid-campaign. The gate emits
  `reviewing` (never `done`) on the handoff. Every review event prints an
  LLM-facing footer: `reviewing` says the job is NOT over,
  `bulk_resolve_requested` says nothing was closed yet and names the ack
  command, `bulk_resolve_expired` says the threads are still open, and
  `review_exhausted` gives the re-arm command with more budget.
- **Only REQUIRED checks block the campaign.** `check_ci` reads the Actions
  run's `/jobs` for the current head sha (never a `gh pr checks` rollup, which
  races state transitions right after a push) and asks GraphQL
  `isRequired(pullRequestId:)` which of them the PR's protection rules demand —
  the `/jobs` endpoint has no such flag, and guessing from a job name would ship
  a red required check. A failing **optional** check is reported in
  `non_blocking` and in the round message but never blocks; `neutral`/`skipped`
  count as passing. If GitHub will not report required-ness, the rollup treats
  every check as required and flags `required_unknown` — failing closed, since a
  spurious "not done" costs rounds while a missed red check costs a merge.
- **The campaign owns its round budget.** While a campaign is live the loop reads
  the campaign's `MaxRounds`, not the build job's, so a 5-round campaign cannot
  run to the job's default 200. Exhausting it emits `review_exhausted` — a
  distinct failure from a build job's "round cap reached without marker",
  because there is no marker in a review round.
- **Pre-merge is a gate; bulk-close is ack-gated, never human-gated.** The
  campaign *reports* readiness — the owner merges once threads read zero, and
  the daemon never merges. Bulk close is a `bulk_resolve` action the LLM may
  invoke: it posts a PR comment (thread IDs + reason), emits
  `bulk_resolve_requested` with an `ack_id`, and applies the mutations **only**
  after a peer ACK (`pi-supervisor ack --event <ack_id>`). Because no human is
  ever present, an unacked request **expires** after `review.ack_timeout`
  (default `30m`) and applies nothing, emitting `bulk_resolve_expired` — the
  threads stay open, which is the safe default. So out-of-scope threads can be
  closed, but never silently and never into a deadlock.
