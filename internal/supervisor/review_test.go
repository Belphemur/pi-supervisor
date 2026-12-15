package supervisor

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"pi-supervisor/internal/job"
)

// Guard rails on the control surface: unknown jobs, double start, start of a
// finished run, and steering an unknown job.
func TestControlSurfaceGuards(t *testing.T) {
	testEnv(t)
	writeJob(t, job.Job{
		Name: "g", Brief: "/tmp/x.md", Worktree: t.TempDir(),
		SessionName: "g", MaxRounds: 1, TimeoutS: 5, PiBin: "true",
	})
	s := newTestSupervisor(t)

	if _, err := s.Status("nope"); err == nil {
		t.Fatal("Status of an unknown job must error")
	}
	if err := s.Start("nope"); err == nil {
		t.Fatal("Start of an unknown job must error")
	}
	if err := s.Stop("nope"); err == nil {
		t.Fatal("Stop of an unknown job must error")
	}
	if _, err := s.Steer("nope", "x", false, false); err == nil {
		t.Fatal("Steer of an unknown job must error")
	}
	if all, ok := s.StatusAll().([]job.Status); !ok || len(all) != 1 || all[0].Name != "g" {
		t.Fatalf("StatusAll = %#v", s.StatusAll())
	}
	// Stop on a job that was never started is a no-op error, not a crash.
	if err := s.Stop("g"); err == nil {
		t.Fatal("Stop of an idle job must report not running")
	}
}

// A run that already reached its marker refuses to restart until the operator
// clears the state (no silent re-run of a finished campaign).
func TestStartRefusesFinishedJob(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)
	dir := t.TempDir()
	report := filepath.Join(dir, "final.md")
	brief := filepath.Join(dir, "brief.md")
	// ADR-0027: the report is written during the round by the pseudo-agent.
	if err := os.WriteFile(brief, []byte("TEST_STREAM MARKER_ALL_DONE WRITE_REPORT="+report), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "finished", Brief: brief, Worktree: t.TempDir(), SessionName: "finished",
		FinalReport: report, Marker: "MARKER_ALL_DONE",
		MaxRounds: 2, TimeoutS: 20, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := newTestSupervisor(t)
	if err := s.Start("finished"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 60*time.Second, func() bool {
		st, _ := s.Status("finished")
		s, ok := st.(job.Status)
		return ok && s.State == "done"
	})
	if err := s.Start("finished"); err == nil || !strings.Contains(err.Error(), "already done") {
		t.Fatalf("Start after done = %v, want a refusal", err)
	}
}

// An empty marker used to be loadable and would livelock to max_rounds: the
// completion gate could never match it. ADR-0024 refuses the def at load;
// the gate-level invariant (an empty marker never completes) is pinned by
// TestGateEmptyMarkerNeverCompletes.
func TestEmptyMarkerDefIsRefused(t *testing.T) {
	testEnv(t)
	dir := t.TempDir()
	report := filepath.Join(dir, "final.md")
	if err := os.WriteFile(report, []byte("stale report from a previous run"), 0o644); err != nil {
		t.Fatal(err)
	}
	// Deliberately no marker, saved verbatim (bypassing writeJob's fixture
	// defaults): the empty marker IS the defect under test.
	j := job.Job{
		Name: "nomarker", Brief: "/tmp/b.md", Cont: "/tmp/c.txt", Worktree: dir,
		FinalReport: report, Marker: "", MaxRounds: 1, TimeoutS: 20,
	}
	if err := job.Save(j); err != nil {
		t.Fatal(err)
	}
	s := New()
	err := s.LoadJobs()
	if err == nil || !strings.Contains(err.Error(), "marker is empty") {
		t.Fatalf("LoadJobs = %v, want a refusal naming the empty marker", err)
	}
	if _, ok := s.jobs["nomarker"]; ok {
		t.Fatal("a refused def must not be registered")
	}
}

// Stop is idempotent while a round is live: the second call reports
// "not running" instead of double-closing the stop channel.
func TestStopTwiceIsSafe(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("TEST_HANG"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "stoppable", Brief: brief, Worktree: t.TempDir(), SessionName: "stoppable",
		MaxRounds: 5, TimeoutS: 60, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := New()
	if err := s.LoadJobs(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	if err := s.Start("stoppable"); err != nil {
		t.Fatal(err)
	}
	waitFor(t, 30*time.Second, func() bool { return s.RunningCount() == 1 })
	if err := s.Stop("stoppable"); err != nil {
		t.Fatalf("first Stop: %v", err)
	}
	if err := s.Stop("stoppable"); err == nil {
		t.Fatal("second Stop must report not running, not panic on a closed channel")
	}
	waitFor(t, 30*time.Second, func() bool {
		st, _ := s.Status("stoppable")
		s, ok := st.(job.Status)
		return ok && s.State == "stopped"
	})
	if s.RunningCount() != 0 {
		t.Fatal("RunningCount must drop to 0 after a stop")
	}
	// State survives on disk so a later start resumes rather than restarts.
	// Stop() writes the terminal state itself, which it does BEFORE the loop
	// goroutine has persisted the round counter it bumps at round start, so
	// the durable record catches up a moment later. Assert on the settled
	// state, not on the instant Stop() returns — this was a fixed-latency
	// race, not a durability bug, and it failed 3/3 on master.
	var st job.State
	waitFor(t, 30*time.Second, func() bool {
		var err error
		if st, err = job.LoadState("stoppable"); err != nil {
			return false
		}
		return st.State == "stopped" && st.Round >= 1
	})
	if st.State != "stopped" || st.Round < 1 {
		t.Fatalf("persisted state = %+v", st)
	}
}

// Starting a job twice is refused: two round loops would fight over one
// session (invariant 1).
func TestStartTwiceRefused(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("TEST_HANG"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "dup", Brief: brief, Worktree: t.TempDir(), SessionName: "dup",
		MaxRounds: 3, TimeoutS: 60, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := New()
	if err := s.LoadJobs(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Shutdown)
	if err := s.Start("dup"); err != nil {
		t.Fatal(err)
	}
	if err := s.Start("dup"); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Fatalf("second Start = %v, want a refusal", err)
	}
}

// Hot reload while a round loop is live must not race on the runner config
// (the review fixed three unlocked r.job reads). -race is the assertion.
func TestReloadWhileRunningIsRaceFree(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("TEST_SLOW SECS=2"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "hot", Brief: brief, Worktree: t.TempDir(), SessionName: "hot",
		MaxRounds: 3, TimeoutS: 30, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := newTestSupervisor(t)
	if err := s.Start("hot"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { // config churn
		defer wg.Done()
		for range 20 {
			hot := j
			hot.Marker = "MARKER_" + time.Now().Format("150405.000000")
			if err := job.Save(hot); err != nil {
				return
			}
			_ = s.Reload()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	go func() { // observer churn
		defer wg.Done()
		for range 50 {
			_ = s.StatusAll()
			_ = s.RunningCount()
			time.Sleep(5 * time.Millisecond)
		}
	}()
	wg.Wait()
	if err := s.Stop("hot"); err != nil {
		t.Fatal(err)
	}
}

// A job file removed from the jobs dir disappears from the next reload;
// a corrupt file is skipped (the daemon keeps the valid defs) but FAILS the
// reload loudly naming the file, per ADR-0024.
func TestReloadDropsAndSkipsJobs(t *testing.T) {
	testEnv(t)
	writeJob(t, job.Job{Name: "keep", Brief: "/tmp/x", Worktree: t.TempDir(), MaxRounds: 1})
	writeJob(t, job.Job{Name: "gone", Brief: "/tmp/x", Worktree: t.TempDir(), MaxRounds: 1})
	s := newTestSupervisor(t)
	first, ok := s.StatusAll().([]job.Status)
	if !ok || len(first) != 2 {
		t.Fatalf("expected two jobs, got %#v", first)
	}
	if err := os.Remove(filepath.Join(job.JobsDir(), "gone.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(job.JobsDir(), "broken.json"), []byte("{oops"), 0o644); err != nil {
		t.Fatal(err)
	}
	// ADR-0024: a corrupt def now FAILS the reload loudly (the error names the
	// file) instead of being a silent skip — the silent-skip class was the
	// mem-claims-analysis outage. The valid def still loaded.
	reloadErr := s.Reload()
	if reloadErr == nil || !strings.Contains(reloadErr.Error(), "broken.json") {
		t.Fatalf("reload = %v, want an error naming broken.json", reloadErr)
	}
	if err := os.Remove(filepath.Join(job.JobsDir(), "broken.json")); err != nil {
		t.Fatal(err)
	}
	all, ok := s.StatusAll().([]job.Status)
	if !ok {
		t.Fatalf("StatusAll = %#v, want []job.Status", s.StatusAll())
	}
	if len(all) != 1 || all[0].Name != "keep" {
		t.Fatalf("after reload = %#v, want only keep", all)
	}
	// A job whose persisted state says "running" is adopted as "stopped"
	// (resumable, never auto-running) when the runner is first created.
	if err := job.SaveState("keep", job.State{State: "running", Round: 2}); err != nil {
		t.Fatal(err)
	}
	fresh := New()
	if err := fresh.LoadJobs(); err != nil {
		t.Fatal(err)
	}
	st, _ := fresh.Status("keep")
	adopted, ok := st.(job.Status)
	if !ok {
		t.Fatalf("adopted status = %#v, want a job.Status", st)
	}
	if adopted.State != "stopped" || adopted.Round != 2 {
		t.Fatalf("adopted state = %+v, want stopped at round 2", adopted)
	}
	// A reload of an EXISTING runner keeps the live state: reload is for
	// config, not for re-reading runtime state (a round in flight must not
	// have its counter rewound to whatever is on disk).
	if err := job.SaveState("keep", job.State{State: "running", Round: 9}); err != nil {
		t.Fatal(err)
	}
	if err := s.Reload(); err != nil {
		t.Fatal(err)
	}
	st, _ = s.Status("keep")
	live, ok := st.(job.Status)
	if !ok {
		t.Fatalf("live status = %#v, want a job.Status", st)
	}
	if live.Round != 0 {
		t.Fatalf("reload re-read runtime state: round = %d, want the live 0", live.Round)
	}
}

// LoadJobs on a missing jobs dir is an error the daemon logs and survives.
func TestLoadJobsMissingDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	s := New()
	if err := s.LoadJobs(); err == nil {
		t.Fatal("missing jobs dir must report an error")
	}
}

// Monitor refreshes the per-job status JSON on its tick, and Shutdown returns
// after the loops are down.
func TestMonitorWritesStatusFileAndShutdown(t *testing.T) {
	testEnv(t)
	pi := fakePiPath(t)
	brief := filepath.Join(t.TempDir(), "brief.md")
	if err := os.WriteFile(brief, []byte("TEST_HANG"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := job.Job{
		Name: "mon", Brief: brief, Worktree: t.TempDir(), SessionName: "mon",
		MaxRounds: 3, TimeoutS: 60, PiBin: pi, BackoffScale: 0.02,
	}
	pinSession(t, &j, brief)
	writeJob(t, j)

	s := New()
	if err := s.LoadJobs(); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	go s.Monitor(stop)
	t.Cleanup(func() { close(stop) })

	if err := s.Start("mon"); err != nil {
		t.Fatal(err)
	}
	_, _, _, statusPath := job.Paths("mon")
	// Wait for THIS run's Monitor tick, not for any file that mentions the
	// job: /tmp/pi_<name>_status.json is a fixed path shared across test
	// processes, so a stale file from a previous run (e.g. left "stopped" by
	// that run's Shutdown) otherwise satisfies the name check and the read
	// below races this run's first 2s tick.
	waitFor(t, 30*time.Second, func() bool {
		data, err := os.ReadFile(statusPath)
		return err == nil && strings.Contains(string(data), `"name": "mon"`) &&
			strings.Contains(string(data), `"state": "running"`)
	})
	data, err := os.ReadFile(statusPath)
	if err != nil {
		t.Fatal(err)
	}
	var st job.Status
	if err := json.Unmarshal(data, &st); err != nil {
		t.Fatalf("status file is not valid JSON: %v", err)
	}
	if st.Name != "mon" || st.State != "running" {
		t.Fatalf("status file = %+v", st)
	}

	// Shutdown closes the supervisor's own stop channel and joins the loops.
	done := make(chan struct{})
	go func() { s.Shutdown(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("Shutdown hung")
	}
	if s.RunningCount() != 0 {
		t.Fatal("jobs still active after Shutdown")
	}
}

// The CI-stall watcher below the cap only observes: no abort frame is written
// and the round keeps running (ADR-0004).
func TestCIStallBelowCapLeavesControlFileAlone(t *testing.T) {
	testEnv(t)
	sess := filepath.Join(t.TempDir(), "session.jsonl")
	if err := os.WriteFile(sess, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	watchStop, watchExited := make(chan struct{}), make(chan struct{})
	r := &runner{
		job: job.Job{Name: "obs", CIStallCap: 5, CIStallIdleS: 1, Worktree: t.TempDir()},
	}
	stopCh := make(chan struct{})
	go func() {
		defer close(watchExited)
		New().watchCIStalls(r, sess, 1, watchStop, stopCh)
	}()
	time.Sleep(300 * time.Millisecond)
	f, err := os.OpenFile(sess, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"content":"gh pr checks — waiting for CI"}` + "\n")
	_ = f.Close()

	// A stall fires, but with cap 5 nothing is interrupted and no frame lands.
	waitFor(t, 10*time.Second, func() bool { return r.stateSnapshot().CIStalls >= 1 })
	time.Sleep(300 * time.Millisecond)
	if data, err := os.ReadFile(job.Ctrl("obs")); err == nil && strings.Contains(string(data), `"abort"`) {
		t.Fatalf("below the cap an abort frame was written: %q", string(data))
	}
	if got := r.stateSnapshot(); got.State == "fatal" {
		t.Fatal("job went fatal below the CI-stall cap")
	}
	close(watchStop)
	<-watchExited
	// Closing the supervisor stop channel also stops the watcher.
	watchStop2, exited2 := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(exited2)
		New().watchCIStalls(r, sess, 2, watchStop2, stopCh)
	}()
	close(stopCh)
	select {
	case <-exited2:
	case <-time.After(5 * time.Second):
		t.Fatal("watcher ignored the supervisor stop channel")
	}
}
