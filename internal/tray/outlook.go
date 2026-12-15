package tray

import (
	"math"
	"time"

	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/quota"
)

// OutlookRow states where one provider's usage is heading, as the single fact
// that matters most now, or returns the zero Row when there is none. In order: a
// full window, which stops work until it resets; a window that runs out before
// its reset at the current pace; otherwise how much of the tightest multi-day
// window can be spent per day until it resets.
//
// Windows that reset since the reading are left out of all three. Once polling
// fails the last two are dropped as well, being read off a rate or a remainder
// the old reading no longer supports; a full window is kept, because it stays
// full until its reset whatever happened since.
func (p *Presenter) OutlookRow(sub Subscription, now time.Time) Row {
	snapshot := sub.State.Snapshot
	if snapshot == nil {
		return Row{}
	}
	windows := currentWindows(snapshot, now)
	if row := p.limitRow(snapshot, windows, now); row != (Row{}) {
		return row
	}
	if sub.State.IsStale() {
		return Row{}
	}
	if row := p.paceRow(snapshot, windows, now); row != (Row{}) {
		return row
	}
	return p.budgetRow(windows, now)
}

func currentWindows(snapshot *quota.Snapshot, now time.Time) []*quota.Utilization {
	var windows []*quota.Utilization
	for _, meter := range snapshot.Meters {
		if window, ok := meter.(*quota.Utilization); ok && !snapshot.Lapsed(window, now) {
			windows = append(windows, window)
		}
	}
	return windows
}

// limitRow names the full window that frees up last, since work resumes only
// when it does. A window with no stated reset is taken to free up last of all.
func (p *Presenter) limitRow(snapshot *quota.Snapshot, windows []*quota.Utilization, now time.Time) Row {
	var binding *quota.Utilization
	for _, window := range windows {
		if window.Percent >= 100 && (binding == nil || freesLater(window, binding)) {
			binding = window
		}
	}
	if binding == nil {
		return Row{}
	}
	row := Row{Label: p.catalog.Text(i18n.OutlookLimitReached, p.meterLabel(binding))}
	switch at, absolute := p.dayAndTime(binding.Reset, now); {
	case snapshot.OverageAvailable:
		row.Detail = p.catalog.Text(i18n.OutlookOnCredits)
	case binding.Reset.IsZero():
	case absolute:
		row.Detail = p.catalog.Text(i18n.OutlookUntil, at)
	default:
		row.Detail = p.catalog.Text(i18n.OutlookBackIn, p.countdown(binding.Reset.Sub(now)))
	}
	return row
}

func freesLater(a, b *quota.Utilization) bool {
	if b.Reset.IsZero() {
		return false
	}
	return a.Reset.IsZero() || a.Reset.After(b.Reset)
}

// paceRow names the window that runs out soonest at its current pace, when one
// runs out before it resets.
func (p *Presenter) paceRow(snapshot *quota.Snapshot, windows []*quota.Utilization, now time.Time) Row {
	var soonest *quota.Utilization
	var runsOut time.Time
	for _, window := range windows {
		if at, ok := window.RunsOutAt(snapshot.ObservedAt); ok && (soonest == nil || at.Before(runsOut)) {
			soonest, runsOut = window, at
		}
	}
	if soonest == nil {
		return Row{}
	}
	row := Row{Label: p.catalog.Text(i18n.OutlookAtThisPace, p.meterLabel(soonest))}
	// Under a minute a projection has nothing left to count down, and "~<1m"
	// claims a precision an average over hours does not have.
	if left := runsOut.Sub(now); left >= time.Minute {
		row.Detail = p.catalog.Text(i18n.OutlookRunsOutIn, p.countdown(left))
	} else {
		row.Detail = p.catalog.Text(i18n.OutlookRunsOutNow)
	}
	return row
}

// budgetRow spreads what is left of the fullest window over the days until it
// resets. Only a window at least a day from its reset qualifies, since a budget
// per day says nothing about less than one, and only one whose reset is within
// its own length, since a later one contradicts the window it belongs to.
func (p *Presenter) budgetRow(windows []*quota.Utilization, now time.Time) Row {
	var tightest *quota.Utilization
	for _, window := range windows {
		left := window.Reset.Sub(now)
		if window.Percent >= 100 || left < minDayAndTime || left > window.Window {
			continue
		}
		if tightest == nil || window.Percent > tightest.Percent {
			tightest = window
		}
	}
	if tightest == nil {
		return Row{}
	}
	days := tightest.Reset.Sub(now).Hours() / 24
	perDay := percentText((100 - max(tightest.Percent, 0)) / days)
	row := Row{Label: p.catalog.Text(i18n.OutlookBudget, p.meterLabel(tightest))}
	if local, ok := nearDay(tightest.Reset, now); ok {
		row.Detail = p.catalog.Text(i18n.OutlookBudgetUntil, perDay, p.catalog.Weekday(local.Weekday()))
	} else {
		row.Detail = p.catalog.Text(i18n.OutlookBudgetDays, perDay, int(math.Round(days)))
	}
	return row
}
