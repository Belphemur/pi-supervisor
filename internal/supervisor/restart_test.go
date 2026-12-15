package supervisor

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"pi-supervisor/internal/job"
)

// TestRestartQuarantinesAndClearsState is the acceptance test for ADR-0010:
// restart --fresh must quarantine the transcript into _archived-stale/, clear
// session_path, and reset the round counter — in that order, with the
// transcript bytes preserved.
func TestRestartQuarantinesAndClearsState(t *testing.T) {
	// Restart ends in job.Save(adopted), so this test MUST run under a temp
	// HOME. Without testEnv it wrote ~/.pi/supervisor/jobs/t.json into the
	// REAL jobs dir, and `pi-supervisor reload` then refused EVERY job ("bad
	// job t.json: ... brief is empty"). Pin the isolation so a future edit
	// cannot drop it silently.
	home := testEnv(t)
	if !strings.HasPrefix(job.JobsDir(), home) {
		t.Fatalf("job dirs are not isolated: job.JobsDir()=%q is outside the temp HOME %q", job.JobsDir(), home)
	}
	dir := t.TempDir()
	// A transcript with real content, so byte preservation is checkable.
	sess := filepath.Join(dir, "sess-abc.jsonl")
	content := []byte(`{"role":"assistant","content":"poisoned context"}` + "\n")
	if err := os.WriteFile(sess, content, 0o644); err != nil {
		t.Fatal(err)
	}

	s := New()
	// Wire a runner by hand: New() has no exported way to inject one, and
	// Restart only touches the runner's job/state fields plus the filesystem.
	r := &runner{
		job:    job.Job{Name: "t", Worktree: dir, SessionPath: sess},
		state:  job.State{Round: 7, State: "stopped"},
		stopCh: make(chan struct{}),
	}
	s.jobs["t"] = r

	// Restart with no live round: Stop() errors "not running", which Restart
	// must treat as "proceed to clear".
	if err := s.Restart("t"); err != nil {
		t.Fatalf("Restart: %v", err)
	}

	// 1. The live transcript is gone from its original path.
	if job.Exists(sess) {
		t.Fatal("original transcript still present after quarantine")
	}
	// 2. It lives under _archived-stale/ with the bytes intact.
	qDir := filepath.Join(dir, "_archived-stale")
	entries, err := os.ReadDir(qDir)
	if err != nil {
		t.Fatalf("no quarantine dir: %v", err)
	}
	if len(entries) != 1 {
		t.Fatalf("quarantine has %d entries, want 1", len(entries))
	}
	got, err := os.ReadFile(filepath.Join(qDir, entries[0].Name()))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(content) {
		t.Fatalf("quarantined bytes differ:\n got %q\nwant %q", got, content)
	}
	// 3. The quarantine name carries the original session id for audit.
	if !strings.HasPrefix(entries[0].Name(), "sess-abc_") {
		t.Fatalf("quarantine name %q lost the original stem", entries[0].Name())
	}
	// 4. The runner's session_path is cleared and the round counter reset.
	r.mu.Lock()
	gotSess, gotRound := r.job.SessionPath, r.state.Round
	r.mu.Unlock()
	if gotSess != "" {
		t.Fatalf("session_path = %q, want empty", gotSess)
	}
	if gotRound != 0 {
		t.Fatalf("round = %d, want 0", gotRound)
	}
}

// A second --fresh on the same job must not re-adopt the file it just
// quarantined: with session_path cleared, FindSession sees nothing in the
// live dir (the transcript is a subdirectory away) and reports no session.
func TestRestartFreshDoesNotReAdoptQuarantined(t *testing.T) {
	// Same isolation requirement: Restart persists the def (job.Save).
	home := testEnv(t)
	if !strings.HasPrefix(job.JobsDir(), home) {
		t.Fatalf("job dirs are not isolated: job.JobsDir()=%q is outside the temp HOME %q", job.JobsDir(), home)
	}
	dir := t.TempDir()
	sess := filepath.Join(dir, "sess-old.jsonl")
	if err := os.WriteFile(sess, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s := New()
	r := &runner{
		job:    job.Job{Name: "t", Worktree: dir, SessionPath: sess},
		state:  job.State{Round: 3, State: "stopped"},
		stopCh: make(chan struct{}),
	}
	s.jobs["t"] = r

	if err := s.Restart("t"); err != nil {
		t.Fatal(err)
	}
	// Discovery must find nothing: the only .jsonl is inside _archived-stale/.
	// FindSession takes the WORKTREE and munges the sessions dir itself — the
	// old MungedSessionsDir(dir) argument double-munged, scanned a directory
	// that cannot exist, and the `got != "" && got == sess` assertion was
	// satisfiable by any empty result, so the ADR-0010 guard was never
	// actually exercised. Assert the strong form: nothing discoverable.
	if got := job.FindSession("t", dir, time.Time{}); got != "" {
		t.Fatalf("FindSession re-adopted a transcript after quarantine: %q", got)
	}
}

// Restart on an unknown job is an error, not a silent no-op.
func TestRestartUnknownJobErrors(t *testing.T) {
	testEnv(t)
	s := New()
	if err := s.Restart("nope"); err == nil {
		t.Fatal("Restart on unknown job returned nil")
	}
}
