// Package poll drives a quota.Provider on a schedule and publishes the result.
// The schedule is not fixed: the delay after each poll is derived from the kind
// of failure that poll produced, because the endpoints being polled are
// undocumented and an aggressive retry against a 429 is the one behaviour most
// likely to get a subscription flagged.
package poll

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/larahfelipe/meterai/internal/quota"
)

const (
	// DefaultInterval is the steady-state cadence. The endpoints publish no
	// RateLimit-* headers, so there is no server-side signal to tune against
	// and shortening this is guesswork with an account-level downside.
	DefaultInterval = 300 * time.Second

	// MaxBackoff caps exponential backoff. Beyond this, waiting longer stops
	// buying reliability and only delays recovery.
	MaxBackoff = 30 * time.Minute

	// DegradedInterval applies to failures no retry can clear: an expired
	// credential needs the user to run their CLI, and a schema change needs a
	// new release. A slower configured cadence still governs.
	DegradedInterval = 15 * time.Minute

	// ManualRefreshFloor is the minimum spacing between user-triggered polls,
	// so that a burst of clicks costs the vendor one request.
	ManualRefreshFloor = 60 * time.Second

	// wakeCheck is how often a wait reads the wall clock. Timers run on the
	// monotonic clock, which macOS and Linux stop while the machine sleeps, so a
	// poll that fell due during sleep would otherwise wait out the rest of its
	// delay again after resume.
	wakeCheck = time.Minute
)

// State is the complete observable state of the poller. It is a value type:
// consumers receive a copy and cannot mutate the poller through it.
type State struct {
	// Snapshot is the most recent successful observation, or nil before the
	// first success. It is deliberately retained across failures so the UI can
	// keep showing the last known figures while degraded.
	Snapshot *quota.Snapshot
	// UpdatedAt is when Snapshot was observed, not when the last poll ran.
	// It and NextPollAt are wall-clock instants with no monotonic reading:
	// measured on a clock that stops during sleep, a reading from before the
	// night would be shown as minutes old.
	UpdatedAt  time.Time
	LastError  error
	NextPollAt time.Time
	// ConsecutiveFailures drives backoff and is reset by any success.
	ConsecutiveFailures int
}

// IsStale reports whether the displayed snapshot predates a failed poll, which
// the UI must disclose so an outdated percentage is never read as current.
func (s State) IsStale() bool { return s.LastError != nil && s.Snapshot != nil }

// Poller polls one provider. Exactly one goroutine may call Run; State,
// Refresh and SetInterval are safe to call concurrently from any goroutine.
//
// INV: mu guards state, lastPollAt, announcedAt, interval and polling. Refresh
// sends on refresh and pollOnce drains it under mu, so the two cannot interleave.
type Poller struct {
	provider quota.Provider

	// now, after and ticker are injected so scheduling is deterministic under test.
	now    func() time.Time
	after  func(time.Duration) <-chan time.Time
	ticker func(time.Duration) (ticks <-chan time.Time, stop func())
	// onUpdate is invoked after every poll, and when a window in the published
	// reading resets, outside the lock. It must not block: the UI adapter is
	// expected to hand off to its own event loop.
	onUpdate func(State)

	mu         sync.RWMutex
	state      State
	lastPollAt time.Time
	// announcedAt is the wall-clock instant state was last handed to onUpdate.
	announcedAt time.Time
	interval    time.Duration
	// polling is set while a fetch is in flight, so a click then is answered by
	// that fetch instead of queueing another behind it.
	polling bool

	// refresh has capacity 1 so a burst of manual requests coalesces into one
	// poll instead of queueing.
	refresh chan struct{}
}

// discardState is the sink for a Poller built without an update callback: the
// state stays readable through State, so there is nothing to publish.
func discardState(State) {}

// New builds a Poller. An interval below DefaultInterval is raised to it:
// callers may configure a slower cadence, never a faster one. onUpdate may be
// nil, in which case the state is still available through State.
func New(provider quota.Provider, interval time.Duration, onUpdate func(State)) *Poller {
	if onUpdate == nil {
		onUpdate = discardState
	}
	return &Poller{
		provider: provider,
		interval: clampInterval(interval),
		now:      time.Now,
		after:    time.After,
		ticker:   newTicker,
		onUpdate: onUpdate,
		refresh:  make(chan struct{}, 1),
	}
}

func newTicker(period time.Duration) (<-chan time.Time, func()) {
	t := time.NewTicker(period)
	return t.C, t.Stop
}

// clampInterval enforces the floor for every entry point that sets a cadence.
// The floor is silently applied rather than reported: a caller asking to poll
// faster gets the safe cadence, since the alternative is refusing to run.
func clampInterval(interval time.Duration) time.Duration {
	if interval < DefaultInterval {
		return DefaultInterval
	}
	return interval
}

// SetInterval changes the steady-state cadence of a running poller. The new
// value governs the delay computed after the next poll: a timer already waiting
// is not cut short, so a change cannot be used to poll sooner than the floor
// allows.
func (p *Poller) SetInterval(interval time.Duration) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.interval = clampInterval(interval)
}

// Vendor is the key of the provider this poller drives. It is readable before
// the first poll and never changes, so a UI can name and list a provider that
// has not answered yet instead of leaving a blank entry until it does.
func (p *Poller) Vendor() string { return p.provider.Vendor() }

// Interval reports the cadence in force.
func (p *Poller) Interval() time.Duration {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.interval
}

func (p *Poller) State() State {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.state
}

// Refresh requests an immediate poll. It reports false when rejected, so the UI
// can say so: the previous poll is inside ManualRefreshFloor, or the vendor
// rate-limited it and the wait it asked for has not elapsed. A poll already in
// flight answers an accepted request rather than being followed by another.
func (p *Poller) Refresh() bool {
	now := p.now()

	p.mu.Lock()
	defer p.mu.Unlock()
	if (!p.lastPollAt.IsZero() && now.Sub(p.lastPollAt) < ManualRefreshFloor) || p.rateLimitedAt(now) {
		return false
	}
	// Charge the floor at acceptance rather than at completion: a queued but
	// unexecuted refresh still counts as "a poll is coming", so a burst of
	// clicks cannot slip several requests through the window before the first
	// one lands.
	p.lastPollAt = now
	if !p.polling {
		select {
		case p.refresh <- struct{}{}:
		default:
		}
	}
	return true
}

// rateLimitedAt reports whether the last poll was rate-limited and the next one
// it scheduled is still in the future. The caller holds p.mu.
func (p *Poller) rateLimitedAt(now time.Time) bool {
	var fe *quota.FetchError
	return errors.As(p.state.LastError, &fe) && fe.Kind == quota.RateLimited && now.Before(p.state.NextPollAt)
}

// Run polls until ctx is cancelled. It polls once immediately so the UI has
// data without waiting a full interval.
func (p *Poller) Run(ctx context.Context) {
	wake, stop := p.ticker(wakeCheck)
	defer stop()
	for {
		if !p.wait(ctx, p.after(p.pollOnce(ctx)), wake) {
			return
		}
	}
}

// wait blocks until the next poll is due, reporting false once ctx is cancelled.
func (p *Poller) wait(ctx context.Context, timer, wake <-chan time.Time) bool {
	for {
		select {
		case <-ctx.Done():
			return false
		case <-timer:
			return true
		case <-p.refresh:
			return true
		case <-wake:
			if p.overdue() {
				return true
			}
			p.announceResets()
		}
	}
}

// announceResets publishes the state again, unchanged, once a window in it has
// reset since it was last published. Nothing about the reading changed, but
// what it means did: the UI stops showing that window as current at the next
// wake check rather than at the next poll, which a slow cadence can put an hour
// away. Snapshot.Lapsed is the rule the UI applies, so the two cannot disagree.
func (p *Poller) announceResets() {
	now := p.now().Round(0)
	p.mu.Lock()
	snapshot, since := p.state.Snapshot, p.announcedAt
	reset := snapshot != nil && slices.ContainsFunc(snapshot.Meters, func(m quota.Meter) bool {
		return snapshot.Lapsed(m, now) && !snapshot.Lapsed(m, since)
	})
	if reset {
		p.announcedAt = now
	}
	published := p.state
	p.mu.Unlock()

	if reset {
		p.onUpdate(published)
	}
}

// overdue reports whether the wall clock, which keeps counting while the
// machine sleeps, is past the scheduled poll. ManualRefreshFloor still applies,
// measured on the monotonic clock, so a clock set forward cannot bring polls
// closer together than a click could.
func (p *Poller) overdue() bool {
	now := p.now()
	p.mu.RLock()
	defer p.mu.RUnlock()
	return !now.Before(p.state.NextPollAt) && now.Sub(p.lastPollAt) >= ManualRefreshFloor
}

// pollOnce performs one poll, publishes the resulting state, and returns the
// delay before the next automatic poll.
func (p *Poller) pollOnce(ctx context.Context) time.Duration {
	p.mu.Lock()
	p.polling = true
	// A refresh accepted before this poll began is answered by it. Left queued,
	// it would start a second fetch the moment this one returned: when the timer
	// and a click arrive together, wait takes only one of them.
	select {
	case <-p.refresh:
	default:
	}
	p.mu.Unlock()

	snapshot, err := p.provider.Fetch(ctx)
	now := p.now()
	wall := now.Round(0)

	p.mu.Lock()
	p.polling = false
	p.lastPollAt = now
	if err == nil {
		p.state.Snapshot = snapshot
		p.state.UpdatedAt = wall
		p.state.LastError = nil
		p.state.ConsecutiveFailures = 0
	} else {
		p.state.LastError = err
		p.state.ConsecutiveFailures++
	}
	delay := backoff(err, p.state.ConsecutiveFailures, p.interval)
	p.state.NextPollAt = wall.Add(delay)
	p.announcedAt = wall
	published := p.state
	p.mu.Unlock()

	p.onUpdate(published)
	return delay
}

// backoff derives the next delay from the failure kind: only genuine transient
// faults escalate, since retrying the others sooner cannot help.
func backoff(err error, consecutiveFailures int, interval time.Duration) time.Duration {
	if err == nil {
		return interval
	}
	var fe *quota.FetchError
	if errors.As(err, &fe) {
		switch fe.Kind {
		case quota.RateLimited:
			// Honour the vendor's own instruction, but never poll faster than
			// the steady-state cadence.
			if fe.RetryAfter > interval {
				return fe.RetryAfter
			}
			return interval
		case quota.Unauthorized, quota.Protocol:
			return max(DegradedInterval, interval)
		}
	}
	// The ceiling is never below the configured cadence: a user who asked to be
	// polled hourly must not start being polled every MaxBackoff because a poll
	// failed, which is backoff producing the one thing it exists to prevent.
	ceiling := max(interval, MaxBackoff)
	// The ceiling in the loop condition bounds the doubling, so an unbounded
	// failure count cannot overflow the duration.
	delay := interval
	for i := 1; i < consecutiveFailures && delay < ceiling; i++ {
		delay *= 2
	}
	if delay > ceiling {
		return ceiling
	}
	return delay
}
