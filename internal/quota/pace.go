package quota

import "time"

// projectionWarmupDivisor sets how much of a window must have passed before its
// average rate is projected: a tenth, which is 30 minutes of a 5-hour session.
// Earlier than that the average is dominated by whatever opened the window, and
// one burst would project a run-out that the next hour of normal use disproves.
const projectionWarmupDivisor = 10

// Lapsed reports whether m's window has reset since this snapshot was observed.
// Its figure then describes an allowance that no longer exists, usually far
// fuller than the one that replaced it, so it must not be shown as current.
func (s *Snapshot) Lapsed(m Meter, now time.Time) bool {
	reset := m.ResetsAt()
	return !reset.IsZero() && reset.After(s.ObservedAt) && !now.Before(reset)
}

// RunsOutAt projects when u reaches 100% if use continues at its average rate
// since the window opened, measured at observedAt, the instant the figure was
// read. It reports a projection only when that comes before the window resets:
// a window that outlasts its own reset never runs out.
//
// ok is also false when the reading cannot support one: no window length or
// reset, nothing used yet, already full, a reset further away than the window is
// long, or too little of the window gone for its average to mean anything.
func (u *Utilization) RunsOutAt(observedAt time.Time) (at time.Time, ok bool) {
	if u.Window <= 0 || u.Reset.IsZero() || !(u.Percent > 0 && u.Percent < 100) {
		return time.Time{}, false
	}
	untilReset := u.Reset.Sub(observedAt)
	if untilReset <= 0 || untilReset > u.Window {
		return time.Time{}, false
	}
	elapsed := u.Window - untilReset
	if elapsed < u.Window/projectionWarmupDivisor {
		return time.Time{}, false
	}
	// The remaining allowance lasts elapsed × (100 − used) / used at the same
	// rate. That quotient grows without bound as used approaches zero, so it is
	// compared with the reset in floating point and converted to a Duration only
	// once it is known to be shorter than one.
	toFull := float64(elapsed) * (100 - u.Percent) / u.Percent
	if toFull >= float64(untilReset) {
		return time.Time{}, false
	}
	return observedAt.Add(time.Duration(toFull)), true
}

// Elapsed is the share of the window gone at t, from 0 to 1: where the reading
// would stand had the allowance been used evenly. It is unknown without the
// window's length, or when the reset does not fall within one window of t.
func (u *Utilization) Elapsed(t time.Time) (share float64, ok bool) {
	if u.Window <= 0 || u.Reset.IsZero() {
		return 0, false
	}
	left := u.Reset.Sub(t)
	if left < 0 || left > u.Window {
		return 0, false
	}
	return 1 - float64(left)/float64(u.Window), true
}
