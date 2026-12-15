package supervisor

// ADR-0027 decision 3: status diagnostics must report marker EVIDENCE, not
// "state == done".

import (
	"testing"

	"pi-supervisor/internal/job"
)

// TestStatusMarkerFoundReflectsTranscriptEvidence pins ADR-0027 decision 3 in
// both directions: a report-driven done with no marker evidence must not
// claim marker_found, and real transcript evidence must be surfaced.
func TestStatusMarkerFoundReflectsTranscriptEvidence(t *testing.T) {
	s := New()
	r := &runner{
		job:    job.Job{Name: "mf"},
		state:  job.State{State: "done", MarkerSeen: false},
		stopCh: make(chan struct{}),
	}
	s.jobs["mf"] = r
	if got := r.snapshot().MarkerFound; got {
		t.Fatal("MarkerFound true on a done job with no marker evidence (report-driven close)")
	}

	r.mu.Lock()
	r.state.State = "running"
	r.state.MarkerSeen = true
	r.mu.Unlock()
	if got := r.snapshot().MarkerFound; !got {
		t.Fatal("MarkerFound false while the transcript latch holds marker evidence")
	}
}
