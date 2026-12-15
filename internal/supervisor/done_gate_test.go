package supervisor

// ADR-0027: the completion gate requires a CLEAN round, and reportReady has
// no mtime slack. Both regressions are pinned against the incident shape
// (progress-rename-migration: a timed-out round closed `done` with
// last_rc=1 on a 94-byte placeholder written before Start).

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"pi-supervisor/internal/job"
)

// TestTimedOutRoundNeverClosesDone is the incident regression: a FRESH final
// report on disk (written by the pseudo-agent during the round, so the mtime
// floor accepts it) plus a round that hits TimeoutS must NOT close the job
// done. The report-driven arm is the one that fired in production, so the
// marker is configured but never emitted.
func TestTimedOutRoundNeverClosesDone(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)

	dir := t.TempDir()
	brief := filepath.Join(dir, "brief.md")
	report := filepath.Join(dir, "final_report.md")
	// TEST_HANG sleeps 3600s; the client aborts it at TimeoutS and returns
	// rc=1. WRITE_REPORT lands during the round (fresh by construction).
	if err := os.WriteFile(brief, []byte("TEST_HANG WRITE_REPORT="+report), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "timeoutgate", Brief: brief, Worktree: t.TempDir(), SessionName: "timeoutgate",
		Marker: "TIMEOUT_GATE_DONE", FinalReport: report,
		MaxRounds: 1, TimeoutS: 1, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := newTestSupervisor(t)
	ch, cancel, _ := s.Watch("timeoutgate")
	defer cancel()
	if err := s.Start("timeoutgate"); err != nil {
		t.Fatal(err)
	}

	var doneEvent bool
	deadline := time.After(90 * time.Second)
	for {
		select {
		case e := <-ch:
			if e.Event == "done" {
				doneEvent = true
			}
			if e.Event == "fatal" {
				goto closed
			}
		case <-deadline:
			t.Fatal("job never reached a terminal verdict")
		}
	}
closed:
	if doneEvent {
		t.Fatal("a timed-out round emitted done — the ADR-0027 exit-code precondition is missing")
	}

	st, err := job.LoadState("timeoutgate")
	if err != nil {
		t.Fatal(err)
	}
	if st.State == "done" {
		t.Fatal("state is done after a timed-out round")
	}
	if st.LastRC == 0 {
		t.Fatalf("last_rc = %d, want non-zero (the round timed out)", st.LastRC)
	}

	// Sanity: the report really was fresh relative to this run, so the mtime
	// rule is NOT what blocked the close — the exit-code precondition is.
	fi, err := os.Stat(report)
	if err != nil {
		t.Fatalf("the pseudo-agent never wrote the report: %v", err)
	}
	started, err := time.Parse(time.RFC3339, st.StartedAt)
	if err != nil {
		t.Fatalf("state has no usable started_at (%q): %v", st.StartedAt, err)
	}
	if fi.ModTime().Before(started) {
		t.Fatalf("report mtime %s is before StartedAt %s — this test must exercise the rc rule, not the mtime floor",
			fi.ModTime(), started)
	}
}

// TestPreCreatedReportDoesNotCloseCleanRound pins ADR-0027 decision 2 at the
// supervisor level: a report written BEFORE Start is stale by construction and
// must not satisfy reportReady on an otherwise clean round. The job asks for
// the report instead of closing done.
func TestPreCreatedReportDoesNotCloseCleanRound(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)

	dir := t.TempDir()
	brief := filepath.Join(dir, "brief.md")
	report := filepath.Join(dir, "final_report.md")
	// The marker rides the run log (TEST_STREAM echoes MARKER_ tokens); no
	// WRITE_REPORT token, so the only report on disk is the stale pre-run one.
	if err := os.WriteFile(brief, []byte("TEST_STREAM MARKER_STALE_DONE"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(report, []byte("placeholder written before Start\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Backdate it well before Start: the old one-minute slack would have
	// accepted a file written seconds before StartedAt.
	old := time.Now().Add(-10 * time.Minute)
	if err := os.Chtimes(report, old, old); err != nil {
		t.Fatal(err)
	}

	j := job.Job{
		Name: "stalereport", Brief: brief, Worktree: t.TempDir(), SessionName: "stalereport",
		Marker: "MARKER_STALE_DONE", FinalReport: report,
		MaxRounds: 2, TimeoutS: 20, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := newTestSupervisor(t)
	ch, cancel, _ := s.Watch("stalereport")
	defer cancel()
	if err := s.Start("stalereport"); err != nil {
		t.Fatal(err)
	}

	var doneEvent, asked bool
	deadline := time.After(60 * time.Second)
	for !asked {
		select {
		case e := <-ch:
			switch e.Event {
			case "done":
				doneEvent = true
			case "report_requested":
				asked = true
			}
		case <-deadline:
			t.Fatal("the job neither closed done nor asked for the report")
		}
	}
	if doneEvent {
		t.Fatal("a report pre-created before Start closed the job done — the mtime floor regressed")
	}
	st, err := job.LoadState("stalereport")
	if err != nil {
		t.Fatal(err)
	}
	if st.State == "done" {
		t.Fatal("state is done on a stale pre-run report")
	}
}

// TestReportReadyFloor is the unit test ADR-0027 decision 4 says was missing:
// reportReady accepts a report written at or after StartedAt, and nothing
// earlier.
func TestReportReadyFloor(t *testing.T) {
	dir := t.TempDir()
	report := filepath.Join(dir, "final.md")
	if err := os.WriteFile(report, []byte("report\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, 12, 14, 18, 46, 24, 0, time.UTC)
	if err := os.Chtimes(report, start, start); err != nil {
		t.Fatal(err)
	}
	stamp := start.Format(time.RFC3339)

	cases := []struct {
		name string
		path string
		when time.Time
		at   string
		want bool
	}{
		{"mtime before StartedAt", report, start.Add(-time.Second), stamp, false},
		{"mtime at StartedAt", report, start, stamp, true},
		{"mtime after StartedAt", report, start.Add(5 * time.Second), stamp, true},
		{"missing file", filepath.Join(dir, "absent.md"), start, stamp, false},
		{"empty StartedAt", report, start, "", true},
		{"unparseable StartedAt", report, start, "not-a-timestamp", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if tc.path == report {
				if err := os.Chtimes(report, tc.when, tc.when); err != nil {
					t.Fatal(err)
				}
			}
			if got := reportReady(tc.path, tc.at); got != tc.want {
				t.Fatalf("reportReady(%q, %q) = %t, want %t", tc.path, tc.at, got, tc.want)
			}
		})
	}
}
