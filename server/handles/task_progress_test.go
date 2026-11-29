package handles

import (
	"testing"

	"github.com/xhofe/tache"
)

func TestTaskInfoKeepsSubOnePercentProgress(t *testing.T) {
	for _, percent := range []float64{0.01, 0.5, 1, 50} {
		if got := normalizeTaskProgress(percent, tache.StateRunning); got != percent {
			t.Errorf("%g%% rendered as %g%%", percent, got)
		}
	}
	if got := normalizeTaskProgress(100, tache.StateRunning); got != 99.9 {
		t.Errorf("running full progress = %g, want 99.9", got)
	}
	if got := normalizeTaskProgress(100, tache.StateSucceeded); got != 100 {
		t.Errorf("succeeded progress = %g, want 100", got)
	}
}
