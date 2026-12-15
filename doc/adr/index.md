# ADR Index — pi-supervisor

Architecture decision records live in this directory, one file per decision,
named `NNNN-slug.md`. This index is the single table of contents: **when you
add or revise an ADR, add or update its row here in the same commit.**

| # | Decision | Status | One-line summary |
|---|---|---|---|
| [0001](0001-go-supervisor-daemon.md) | pi-supervisor as a Go systemd daemon | Accepted | Bash resume loop replaced by a `--user` daemon over a Unix socket |
| [0002](0002-daemon-native-client-and-status.md) | Daemon-native RPC client + parallel-session status | Accepted | pi RPC client in Go; status reflects all parallel sessions |
| [0003](0003-session-notifications.md) | Daemon-to-Hermes session notifications | Accepted | Blocking `watch` streams events; no cronjob, no pulling |
| [0004](0004-ci-stall-awareness.md) | CI-stall awareness | Accepted | Detect the answer-code-review park; cap retries, intervene |
| [0005](0005-steer-acknowledgements.md) | Steer acknowledgements | Accepted | Every steer reports a real outcome via per-frame ack records |
| [0006](0006-run-metadata-pr-url.md) | PR URL as run metadata | Accepted | Best-effort transcript scrape; `""` = never linked, not an error |
| [0007](0007-steer-interrupt.md) | `steer --interrupt` | Accepted | Opt-in SIGINT of pi's group before delivering the frame; fail-loud |
| [0008](0008-cobra-viper-cli.md) | cobra + viper CLI, completion, exit codes | Accepted | 2 = usage/validation, 1 = refusal, 0 = success; idempotent completion |
| [0009](0009-version-by-commit.md) | Version by commit id | Accepted | `-ldflags` injection by install.sh; `dev` fallback |
| [0010](0010-clean-session-restart.md) | Clean-session restart + empty-turn stall | Accepted | `restart --fresh` quarantines the JSONL; empty-turn needs stall + no tool_use |
| [0011](0011-transcript-is-the-completion-surface.md) | Transcript is the completion surface | Accepted | Marker read live from assistant text blocks, never the run log |
| [0012](0012-review-subcommand.md) | Daemon-orchestrated review campaigns | Accepted | Six shim verbs, `PRRT_` ids, answer-before-resolve, ack-gated bulk close |
| [0013](0013-dogfooding-findings.md) | Dogfooding findings | Accepted | `fault.Kind` closed enum = one refusal vocabulary everywhere |
| [0014](0014-task-completion-watch.md) | TaskUpdate completion notifications | Accepted | JSON-confirmed task completions release `watch -t`; job keeps running |
| [0015](0015-watch-reconnect.md) | Watch survives a daemon restart | Accepted | Live streams reconnect with bounded backoff; precheck re-derives state |
| [0016](0016-manual-review-reentry.md) | Manual review re-entry on a done job | Accepted | `review --pr N` arms AND starts; campaign owns its round budget |
| [0017](0017-watch-driven-resume.md) | Watch-driven resume across restarts | Accepted | Only actively watched jobs auto-resume; daemon's own stop stays stopped |
| [0018](0018-review-own-session.md) | Review campaigns run in their own session | Accepted | `review_brief` clears the build pin at arm; campaign LAUNCHes fresh |
| [0019](0019-mid-round-thread-reminders.md) | Mid-round thread reminders | Accepted | Open threads re-steered into the live reviewing round; plain steer, no interrupt |
| [0020](0020-report-is-the-completion-signal.md) | Report is the completion signal | Accepted | Supersedes ADR-0011's conjunction: full report = done; marker-but-no-report = 2 asks, then fatal |
| [0021](0021-model-usage-is-scraped-from-the-transcript.md) | Model usage is scraped from the transcript | Accepted | `models_used` + `current_model` from assistant records' provider/model pair — the job def is a request, the transcript is evidence |
| [0022](0022-hermes-plugin.md) | Hermes plugin — typed tools, server-side watch arm | Accepted | `hermes-plugin/` ships with the daemon; `pi_watch` arms via `ctx.dispatch_tool` (flags in code, verified) — flash models can no longer drop the notify flag |
| [0023](0023-pr-url-repo-derivation.md) | PR URL repo derivation | Proposed | Git remote is authority for owner/repo; non-matching scraped URLs are discarded, not latched |
| [0024](0024-job-def-contract-enforced.md) | Job-def contract enforced at load + `job` CLI | Accepted | Unknown keys/missing fields refuse the def (reload exits 1 naming the file); `pi-supervisor job create` replaces hand-written JSON |
| [0025](0025-janitor-terminal-job-archive.md) | Janitor — automatic archival of terminal jobs | Accepted | Daemon goroutine sweeps at start + hourly: terminal jobs older than 7 days (no open review baseline) move def+state→`_archive/`, session→`_archived-stale/` — revalidated under held locks, link-then-remove, targeted runner removal; TERMINAL `job_archived`; `stopped` never archived |
| [0026](0026-round-ends-on-agent-settled.md) | Round ends on `agent_settled` | Accepted | pi emits `agent_end` per retry attempt; the round closes on settle (fallback boundary), a bare end held 5s, aborted settles ignored — fixes the 429 chain that never advanced (xerif-sync-resolve) |
| [0027](0027-completion-gate-requires-clean-round.md) | Completion gate requires a clean round | Proposed | `rc != 0` never closes `done` (neither marker nor report driven); `reportReady`'s 1-min mtime slack removed so a pre-run placeholder can never satisfy it; `marker_found` and the `done` footer stop claiming a marker that was never emitted — fixes the timed-out-round false `done` (progress-rename-migration) |
