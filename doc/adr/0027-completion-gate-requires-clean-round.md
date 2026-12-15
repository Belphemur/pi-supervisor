# ADR-0027: The completion gate requires a CLEAN round — a timed-out round never closes the job done

## Status

Proposed (2026-12-14). Root-caused from the `progress-rename-migration`
false-`done` (2026-12-15T00:16:54Z): round 1 hit the 1800 s cap (`rc=1`
TIMEOUT) after 2 of 5 tasks, the job closed `done`, the watch printed
"reached its marker", and the remaining work never ran. Two independent
holes in the ADR-0020 report-driven completion gate combined:
the gate never looks at the round's exit code, and `reportReady`'s
one-minute mtime slack accepts a placeholder report written seconds
before `Start`.

## Context

### The incident (2026-12-14 18:46 EDT, job `progress-rename-migration`)

- A 94-byte placeholder report was written at 18:46:19
  (`(final report goes here; overwrite this header)`).
- `Start` at 18:46:24 stamped `StartedAt` = 18:46:24. The report's mtime
  is 5 s **before** `StartedAt`.
- Round 1 ran 1830 s and hit `timeout_s: 1800`. The client sent `abort`,
  drained, and returned `rc=1`, `Err="TIMEOUT"`
  (`internal/client/client.go:291,305`).
- At the round boundary the completion gate evaluated
  (`internal/supervisor/supervisor.go:1461-1464`):
  `reportOK := j.FinalReport != "" && reportReady(j.FinalReport, startedAt)`
  → **true** (see below); `ReportDeclaresIncomplete` → false (a placeholder
  has no "PARTIAL"/"not done" line);
  `case !reviewing && j.Marker != "" && reportOK:` → **`done`**.
- State written: `state: done, last_rc: 1, last_duration_s: 1830`.
  Events: `round_done rc=1` then `done` in the same second.
- The watch footer printed `THE RUN IS OVER — progress-rename-migration
  reached its marker.` (`cmd/pi-supervisor/main.go:395`) — neither a marker
  was emitted nor a report written. `status` reported
  `marker_found: true` because `Status()` derives it from
  `state == "done"` (`supervisor.go:315`).
- Work delivered: commits for tasks 1–2 only. Tasks 3–5 (cppcheck, doc
  lockstep, PR, report) never ran, and a `done` job refuses `start`
  (`KindAlreadyDone`).

### The two holes

1. **No exit-code precondition.** `reportOK` + a configured marker was
   sufficient for `done` regardless of how the round ended. `rc=1`
   (TIMEOUT / provider error) and `rc=2` (stdout closed without
   `agent_end`) are aborted rounds: the agent was cut mid-turn. The
   gate still treats them as completion evidence.
2. **`reportReady`'s one-minute slack.** `reportReady`
   (`supervisor.go:1733-1745`) returns
   `!fi.ModTime().Before(t.Add(-time.Minute))`, i.e. a report whose mtime
   is up to 60 s BEFORE `StartedAt` counts as "written during THIS run".
   The comment explains the slack as the operator-recovery flow ("write
   the report, then Start" — mealime-scroll, 2026-10-08), but that flow
   does not need it: `Start` only stamps `StartedAt` when it is empty
   (`supervisor.go:391-392`), so starting a fatal job keeps the OLD floor
   and a recovery report written later is already newer; a
   `restart --fresh` clears `StartedAt` AND quarantines the existing
   report (`supervisor.go:539,556-564`). The slack therefore only admits
   a pre-run placeholder.

### Scale of the class

Scanning `~/.pi/supervisor/events/*.jsonl` (2026-12-14): **14 `done`
events follow a `round_done` with `rc != 0` in the same round.** Two
shapes:

- **Legit-but-aborted** — a real report written just before the cap,
  e.g. `wake-resume-bench`: report 4,756 B at 23:33:07, timeout at
  23:34:02 (report mtime is 30 min after `StartedAt`, so hole 2 is not
  involved; only hole 1).
- **False done** — the incident shape: a placeholder (94 B) inside the
  slack + an aborted round.

The `ReportDeclaresIncomplete` guard (`internal/job/report_status.go:41`)
cannot catch a placeholder: it is anchored on explicit status / "not
done" / "do not emit the marker" / follow-up declarations, none of which
a stub carries.

## Decision

1. **The build-phase completion gate requires a CLEAN round.**
   A round that returned `rc != 0` never closes `done` — neither
   marker-driven nor report-driven, and it does not arm a report ask.
   The loop falls through to its normal backoff and resumes the same
   session next round (the resume prompt re-derives state from the task
   board). Implemented by gating the completion block on `rc == 0`.
   - `rc == 0` is the client's "round ended on its own terms" verdict
     (`agent_settled`, ADR-0026). `rc=1` (TIMEOUT/error) and `rc=2`
     (stdout closed) are aborted rounds.
   - The review-campaign gate (`s.reviewGate`) is unchanged and stays
     outside this precondition (data-driven, not round-verdict-driven).
   - The cap / instant-exit / capture-session paths are unchanged.
2. **`reportReady` requires the report to have been written during THIS
   run; the one-minute slack is removed.**
   `!fi.ModTime().Before(t)` (mtime >= `StartedAt`). Its documented
   rationale is unreachable: `Start` preserves a non-empty `StartedAt`
   (recovery writes after the old floor) and `restart --fresh`
   quarantines the previous report. Any pre-run placeholder is now
   stale by construction.
3. **The done diagnostics stop lying.**
   - `Status().MarkerFound` reflects the actual marker evidence, not
     "state == done": it must not report `true` for a report-driven
     close where no marker was ever seen.
   - The `done` watch footer must not print "reached its marker" for a
     report-driven close — it prints the completion reason the daemon
     already carries on the event (`marker ... detected` vs
     `final report ... complete`).
4. **Regression tests against the incident shape.**
   - fake-pi gains a timeout fixture (or reuse `TEST_HANG` with
     `TimeoutS: 1`): a fresh report on disk + a timed-out round must end
     NOT `done` (it goes to the next round / cap fatal), and no `done`
     event may be emitted.
   - A report pre-created before `Start` must not satisfy `reportReady`
     for a clean round either: the job asks for the report (or keeps
     looping) instead of closing done.
   - The tests that pre-write the report before `Start` (they relied on
     the slack) are updated to write it during the round — the pseudo
     agent writing the report is the contract they should exercise.

## Consequences

- A timed-out round with a real, fresh report (`wake-resume-bench`
  class) costs ONE extra round: the loop resumes the session; the agent
  sees its own report and re-confirms; the clean round closes `done`.
  That is the fail-safe direction the gate already chose for partial
  reports: never silently stop on an unverified round.
- `status.marker_found` and the watch footer now tell the truth: a
  report-driven close is distinguishable from a marker-driven close.
- A pre-created placeholder report can no longer close a job — neither
  on a clean round (mtime floor) nor on an aborted round (rc
  precondition).
- Existing tests that write `final_report` before `Start` and expect
  `done` need the write moved into the round; `reportReady` has no unit
  test today (a gap this ADR closes).

## Alternatives considered

- **Keep closing done on rc != 0 when the report is fresh, and only
  tighten the mtime floor.** Fixes the incident (placeholder is older
  than `StartedAt`) but still closes `done` on an aborted round whose
  report is a stale-but-fresh-looking partial. Rejected: an aborted
  round is not a completion surface.
- **Detect placeholder content ("goes here", minimum size).** Over-fits
  the orchestrator's stub wording; a truly empty-but-clean round would
  still slip through. Rejected in favour of the exit-code and mtime
  rules, which are structural.
- **Drop the report-driven `done` and restore the marker-AND-report
  conjunction (ADR-0011).** Rejected by ADR-0020 for the
  position-restore false fatal; this ADR narrows ADR-0020 rather than
  reverting it.
- **Make `done` re-openable (allow `start` on done).** Out of scope and
  a different decision (ADR-0016 already covers the review re-entry
  path). Fix the false-done at the source instead.
