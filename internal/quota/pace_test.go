package quota

import (
	"math"
	"testing"
	"time"
)

var observed = time.Date(2026, 7, 25, 12, 0, 0, 0, time.UTC)

const session = 5 * time.Hour

func TestLapsed(t *testing.T) {
	snapshot := &Snapshot{ObservedAt: observed}
	reset := observed.Add(time.Hour)
	cases := []struct {
		name  string
		meter Meter
		now   time.Time
		want  bool
	}{
		{"before the reset", &Utilization{Reset: reset}, reset.Add(-time.Second), false},
		{"at the reset", &Utilization{Reset: reset}, reset, true},
		{"after the reset", &Utilization{Reset: reset}, reset.Add(12 * time.Minute), true},
		{"no reset instant", &Utilization{}, reset.Add(time.Hour), false},
		// A vendor that reports a reset already behind it at observation time is
		// stating its current figure, not one from before that reset.
		{"reset before the reading", &Utilization{Reset: observed.Add(-time.Minute)}, observed.Add(time.Hour), false},
		{"reset at the reading", &Utilization{Reset: observed}, observed.Add(time.Hour), false},
		{"a balance resets too", &Balance{Reset: reset}, reset.Add(time.Minute), true},
	}
	for _, tc := range cases {
		if got := snapshot.Lapsed(tc.meter, tc.now); got != tc.want {
			t.Errorf("%s: Lapsed = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// window builds a session window read at observed, elapsed into its length.
func window(percent float64, elapsed time.Duration) *Utilization {
	return &Utilization{Percent: percent, Window: session, Reset: observed.Add(session - elapsed)}
}

func TestRunsOutAtProjectsTheAverageRate(t *testing.T) {
	// 78% in 2h06 leaves 22%, which lasts 2h06 × 22/78 ≈ 35m32s at the same rate.
	elapsed := 2*time.Hour + 6*time.Minute
	at, ok := window(78, elapsed).RunsOutAt(observed)
	if !ok {
		t.Fatal("RunsOutAt reported no projection for a window running ahead of its reset")
	}
	want := observed.Add(elapsed * 22 / 78)
	if d := at.Sub(want); d < -time.Second || d > time.Second {
		t.Errorf("RunsOutAt = %v, want %v", at, want)
	}
}

func TestRunsOutAtStatesNothingThatOutlastsTheReset(t *testing.T) {
	cases := map[string]*Utilization{
		// 40% in half the window: on pace to finish at 80%.
		"under pace": window(40, session/2),
		// Exactly on pace reaches 100% at the reset, which is not before it.
		"on pace": window(50, session/2),
		// So little used that the quotient would overflow a Duration.
		"barely used": window(1e-12, session/2),
	}
	for name, u := range cases {
		if at, ok := u.RunsOutAt(observed); ok {
			t.Errorf("%s: RunsOutAt = %v, want no projection", name, at)
		}
	}
}

func TestRunsOutAtRefusesReadingsThatCannotSupportIt(t *testing.T) {
	warmup := session / projectionWarmupDivisor
	cases := map[string]*Utilization{
		"no window length": {Percent: 80, Reset: observed.Add(time.Hour)},
		"no reset":         {Percent: 80, Window: session},
		"nothing used":     window(0, session/2),
		"negative":         window(-5, session/2),
		"full":             window(100, session/2),
		"overage":          window(130, session/2),
		"not a number":     window(math.NaN(), session/2),
		"before warm-up":   window(90, warmup-time.Second),
		// The reset is further away than the window is long, so the window cannot
		// have opened yet: the two fields contradict each other.
		"reset beyond the window": {Percent: 80, Window: session, Reset: observed.Add(session + time.Minute)},
		"reset already passed":    {Percent: 80, Window: session, Reset: observed.Add(-time.Minute)},
		"reset at the reading":    {Percent: 80, Window: session, Reset: observed},
	}
	for name, u := range cases {
		if at, ok := u.RunsOutAt(observed); ok {
			t.Errorf("%s: RunsOutAt = %v, want no projection", name, at)
		}
	}
	if _, ok := window(90, warmup).RunsOutAt(observed); !ok {
		t.Error("RunsOutAt refused a reading exactly at the end of the warm-up")
	}
}

// The rate is measured when the figure was read, not when the menu is opened:
// the same reading projects the same instant however late it is looked at.
func TestRunsOutAtIsAnchoredToTheReading(t *testing.T) {
	u := window(78, 2*time.Hour)
	first, ok := u.RunsOutAt(observed)
	if !ok {
		t.Fatal("no projection")
	}
	if again, _ := u.RunsOutAt(observed); !again.Equal(first) {
		t.Errorf("RunsOutAt is not deterministic: %v then %v", first, again)
	}
	if !first.After(observed) || !first.Before(u.Reset) {
		t.Errorf("RunsOutAt = %v, want between the reading %v and the reset %v", first, observed, u.Reset)
	}
}

func TestElapsedPlacesTheReadingWithinItsWindow(t *testing.T) {
	cases := []struct {
		name  string
		left  time.Duration
		share float64
		ok    bool
	}{
		{"just opened", session, 0, true},
		{"halfway", session / 2, 0.5, true},
		{"at the reset", 0, 1, true},
		{"reset before the reading", -time.Minute, 0, false},
		{"reset beyond the window", session + time.Minute, 0, false},
	}
	for _, tc := range cases {
		u := &Utilization{Percent: 40, Reset: observed.Add(tc.left), Window: session}
		share, ok := u.Elapsed(observed)
		if ok != tc.ok || share != tc.share {
			t.Errorf("%s: Elapsed = %v, %v; want %v, %v", tc.name, share, ok, tc.share, tc.ok)
		}
	}
	for name, u := range map[string]*Utilization{
		"no window": {Percent: 40, Reset: observed.Add(time.Hour)},
		"no reset":  {Percent: 40, Window: session},
	} {
		if _, ok := u.Elapsed(observed); ok {
			t.Errorf("%s: Elapsed reported a share", name)
		}
	}
}
