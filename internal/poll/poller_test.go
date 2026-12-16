package poll

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/larahfelipe/meterai/internal/quota"
)

// scriptedProvider returns a queued result per call; the final entry repeats
// once the script is exhausted.
type scriptedProvider struct {
	mu      sync.Mutex
	script  []result
	callNum int
}

type result struct {
	snapshot *quota.Snapshot
	err      error
}

func (s *scriptedProvider) Vendor() string { return "test" }

func (s *scriptedProvider) Fetch(context.Context) (*quota.Snapshot, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := s.callNum
	if i >= len(s.script) {
		i = len(s.script) - 1
	}
	s.callNum++
	return s.script[i].snapshot, s.script[i].err
}

func (s *scriptedProvider) calls() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.callNum
}

// harness drives the poller's clock and timer deterministically: delays
// records every scheduled delay, and tick releases the current wait.
type harness struct {
	delays chan time.Duration
	tick   chan time.Time
	// wake stands in for the ticker that reads the wall clock during a wait.
	wake   chan time.Time
	states chan State
	clock  time.Time
	mu     sync.Mutex
}

func (h *harness) advance(d time.Duration) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.clock = h.clock.Add(d)
}

func (h *harness) now() time.Time {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.clock
}

func newHarness(t *testing.T, provider quota.Provider, interval time.Duration) (*Poller, *harness, context.CancelFunc) {
	t.Helper()
	p, h := newIdleHarness(provider, interval)
	return p, h, h.run(t, p)
}

// newIdleHarness builds a poller on the harness without starting it, for a test
// that has to act before the first poll.
func newIdleHarness(provider quota.Provider, interval time.Duration) (*Poller, *harness) {
	h := &harness{
		delays: make(chan time.Duration, 32),
		tick:   make(chan time.Time),
		wake:   make(chan time.Time),
		states: make(chan State, 32),
		clock:  time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC),
	}
	p := New(provider, interval, func(s State) { h.states <- s })
	p.now = h.now
	p.after = func(d time.Duration) <-chan time.Time {
		h.delays <- d
		return h.tick
	}
	p.ticker = func(time.Duration) (<-chan time.Time, func()) { return h.wake, func() {} }
	return p, h
}

func (h *harness) run(t *testing.T, p *Poller) context.CancelFunc {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		p.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		// Release a poller parked on the timer so Run can observe ctx.Done.
		select {
		case h.tick <- time.Time{}:
		case <-done:
		case <-time.After(time.Second):
			t.Error("Run did not exit after cancellation")
		}
		<-done
	})
	return cancel
}

// nextCycle waits for one completed poll and returns the published state plus
// the delay scheduled after it.
func (h *harness) nextCycle(t *testing.T) (State, time.Duration) {
	t.Helper()
	select {
	case s := <-h.states:
		select {
		case d := <-h.delays:
			return s, d
		case <-time.After(2 * time.Second):
			t.Fatal("poller did not schedule a next poll")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("poller did not publish a state")
	}
	return State{}, 0
}

func okSnapshot(percent float64) *quota.Snapshot {
	return &quota.Snapshot{
		Vendor: "test",
		Meters: []quota.Meter{&quota.Utilization{
			MeterID: "test:session", Name: "Session", Percent: percent,
			Level: quota.SeverityNormal, IsActive: true,
		}},
	}
}

func TestPollerPublishesFirstResultWithoutWaiting(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(23)}}}
	_, h, _ := newHarness(t, provider, DefaultInterval)

	state, delay := h.nextCycle(t)
	if state.Snapshot == nil || state.Snapshot.Primary().(*quota.Utilization).Percent != 23 {
		t.Fatalf("first poll did not publish the snapshot: %+v", state)
	}
	if delay != DefaultInterval {
		t.Errorf("delay after success = %v, want %v", delay, DefaultInterval)
	}
	if !state.NextPollAt.Equal(h.now().Add(DefaultInterval)) {
		t.Errorf("NextPollAt = %v", state.NextPollAt)
	}
	if state.IsStale() {
		t.Errorf("healthy state misreported as stale: %+v", state)
	}
}

func TestPollerBacksOffExponentiallyOnTransientFailure(t *testing.T) {
	transient := &quota.FetchError{Kind: quota.Transient, Vendor: "test", Err: errors.New("dial timeout")}
	provider := &scriptedProvider{script: []result{{err: transient}}}
	_, h, _ := newHarness(t, provider, DefaultInterval)

	// 5m, 10m, 20m, then the cap: 8x the interval is 40m, past MaxBackoff.
	want := []time.Duration{
		DefaultInterval,
		2 * DefaultInterval,
		4 * DefaultInterval,
		MaxBackoff,
		MaxBackoff,
		MaxBackoff,
	}
	for i, wantDelay := range want {
		state, delay := h.nextCycle(t)
		if delay != wantDelay {
			t.Fatalf("failure %d: delay = %v, want %v", i+1, delay, wantDelay)
		}
		if state.ConsecutiveFailures != i+1 {
			t.Errorf("failure %d: ConsecutiveFailures = %d", i+1, state.ConsecutiveFailures)
		}
		h.tick <- time.Time{}
	}
}

// Backoff exists to poll less often, never more. A cadence the user configured
// past MaxBackoff is a slower one, so the cap must not pull it back down: an
// hourly poller that starts failing must not begin polling every 30 minutes.
func TestBackoffNeverPollsFasterThanTheConfiguredCadence(t *testing.T) {
	transient := &quota.FetchError{Kind: quota.Transient, Vendor: "test", Err: errors.New("dial timeout")}
	const slower = 2 * MaxBackoff

	for failures := 1; failures <= 8; failures++ {
		if got := backoff(transient, failures, slower); got < slower {
			t.Errorf("failure %d: delay = %v, want at least the configured %v", failures, got, slower)
		}
	}
	if got := backoff(transient, 8, slower); got != slower {
		t.Errorf("delay = %v, want the cadence itself as the ceiling", got)
	}
	// A rate-limit instruction shorter than the cadence is already floored at it.
	limited := &quota.FetchError{Kind: quota.RateLimited, Vendor: "test", RetryAfter: time.Second, Err: errors.New("429")}
	if got := backoff(limited, 1, slower); got != slower {
		t.Errorf("rate-limited delay = %v, want the configured %v", got, slower)
	}
	// Waiting cannot fix these, but neither may they poll a slow cadence faster.
	for _, kind := range []quota.FetchErrorKind{quota.Unauthorized, quota.Protocol} {
		degraded := &quota.FetchError{Kind: kind, Vendor: "test", Err: errors.New("degraded")}
		if got := backoff(degraded, 1, slower); got != slower {
			t.Errorf("%v delay = %v, want the configured %v", kind, got, slower)
		}
	}
}

func TestPollerResetsBackoffAfterRecovery(t *testing.T) {
	transient := &quota.FetchError{Kind: quota.Transient, Vendor: "test", Err: errors.New("dial timeout")}
	provider := &scriptedProvider{script: []result{
		{err: transient}, {err: transient}, {snapshot: okSnapshot(7)}, {err: transient},
	}}
	_, h, _ := newHarness(t, provider, DefaultInterval)

	if _, d := h.nextCycle(t); d != DefaultInterval {
		t.Fatalf("first failure delay = %v", d)
	}
	h.tick <- time.Time{}
	if _, d := h.nextCycle(t); d != 2*DefaultInterval {
		t.Fatalf("second failure delay = %v", d)
	}
	h.tick <- time.Time{}

	state, delay := h.nextCycle(t)
	if state.LastError != nil || state.ConsecutiveFailures != 0 {
		t.Errorf("success did not clear the failure state: %+v", state)
	}
	if delay != DefaultInterval {
		t.Errorf("delay after recovery = %v, want %v", delay, DefaultInterval)
	}
	h.tick <- time.Time{}

	// The next failure must restart from the base interval, not resume the
	// previous escalation.
	if _, d := h.nextCycle(t); d != DefaultInterval {
		t.Errorf("backoff resumed after a success: %v", d)
	}
}

func TestPollerKeepsLastSnapshotWhileDegraded(t *testing.T) {
	provider := &scriptedProvider{script: []result{
		{snapshot: okSnapshot(42)},
		{err: &quota.FetchError{Kind: quota.Transient, Vendor: "test", Err: errors.New("offline")}},
	}}
	_, h, _ := newHarness(t, provider, DefaultInterval)

	h.nextCycle(t)
	h.tick <- time.Time{}
	state, _ := h.nextCycle(t)

	if state.Snapshot == nil {
		t.Fatal("a failed poll discarded the last good snapshot")
	}
	if got := state.Snapshot.Primary().(*quota.Utilization).Percent; got != 42 {
		t.Errorf("stale snapshot = %v%%, want 42%%", got)
	}
	if !state.IsStale() {
		t.Error("IsStale must be true when showing a snapshot older than the last poll")
	}
}

func TestPollerScheduleByFailureKind(t *testing.T) {
	cases := map[string]struct {
		err  error
		want time.Duration
	}{
		"rate limited honours Retry-After": {
			err:  &quota.FetchError{Kind: quota.RateLimited, RetryAfter: 20 * time.Minute, Err: errors.New("429")},
			want: 20 * time.Minute,
		},
		"rate limited never polls faster than the cadence": {
			err:  &quota.FetchError{Kind: quota.RateLimited, RetryAfter: 5 * time.Second, Err: errors.New("429")},
			want: DefaultInterval,
		},
		"expired credential waits for user action": {
			err:  &quota.FetchError{Kind: quota.Unauthorized, Err: errors.New("401")},
			want: DegradedInterval,
		},
		"schema change waits for a fix": {
			err:  &quota.FetchError{Kind: quota.Protocol, Err: errors.New("unparseable")},
			want: DegradedInterval,
		},
		"untyped error is treated as transient": {
			err:  errors.New("bare error"),
			want: DefaultInterval,
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			provider := &scriptedProvider{script: []result{{err: tc.err}}}
			_, h, _ := newHarness(t, provider, DefaultInterval)
			_, delay := h.nextCycle(t)
			if delay != tc.want {
				t.Errorf("delay = %v, want %v", delay, tc.want)
			}
		})
	}
}

func TestRefreshIsRateLimitedByFloor(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(7)}}}
	p, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	if p.Refresh() {
		t.Error("a refresh immediately after a poll must be rejected")
	}
	h.advance(ManualRefreshFloor - time.Second)
	if p.Refresh() {
		t.Error("a refresh inside the floor must be rejected")
	}
	h.advance(2 * time.Second)
	if !p.Refresh() {
		t.Fatal("a refresh past the floor must be accepted")
	}

	state, _ := h.nextCycle(t)
	if state.Snapshot == nil {
		t.Fatal("accepted refresh did not produce a poll")
	}
	if provider.calls() != 2 {
		t.Errorf("provider calls = %d, want 2", provider.calls())
	}
}

// A manual refresh may not arrive before a rate limit's Retry-After.
func TestRefreshHonoursARateLimit(t *testing.T) {
	limited := &quota.FetchError{Kind: quota.RateLimited, RetryAfter: time.Hour, Err: errors.New("429")}
	provider := &scriptedProvider{script: []result{{err: limited}, {snapshot: okSnapshot(7)}}}
	p, h, _ := newHarness(t, provider, DefaultInterval)
	if _, delay := h.nextCycle(t); delay != time.Hour {
		t.Fatalf("delay = %v, want the vendor's Retry-After", delay)
	}

	h.advance(2 * ManualRefreshFloor)
	if p.Refresh() {
		t.Error("a refresh inside the vendor's Retry-After must be rejected")
	}
	h.advance(time.Hour)
	if !p.Refresh() {
		t.Fatal("a refresh once the Retry-After has elapsed must be accepted")
	}
	if state, _ := h.nextCycle(t); state.Snapshot == nil {
		t.Fatal("accepted refresh did not produce a poll")
	}
	if provider.calls() != 2 {
		t.Errorf("provider calls = %d, want 2", provider.calls())
	}
}

// Only a rate limit holds a click back past the floor.
func TestRefreshAfterOtherFailuresWaitsOnlyForTheFloor(t *testing.T) {
	expired := &quota.FetchError{Kind: quota.Unauthorized, Err: errors.New("401")}
	provider := &scriptedProvider{script: []result{{err: expired}, {snapshot: okSnapshot(7)}}}
	p, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	h.advance(ManualRefreshFloor)
	if !p.Refresh() {
		t.Fatal("a refresh past the floor after a non-rate-limit failure must be accepted")
	}
	if state, _ := h.nextCycle(t); state.Snapshot == nil {
		t.Fatal("accepted refresh did not produce a poll")
	}
}

func TestRefreshBurstCollapsesToOnePoll(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(7)}}}
	p, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	h.advance(2 * ManualRefreshFloor)
	if !p.Refresh() {
		t.Fatal("the first refresh past the floor must be accepted")
	}
	// The floor is charged at acceptance, so the rest of the burst is refused
	// without ever reaching the poller. Without that, several requests slip
	// through in the window before the first poll updates lastPollAt.
	for i := 1; i < 8; i++ {
		if p.Refresh() {
			t.Fatalf("refresh %d was accepted inside the floor", i)
		}
	}

	h.nextCycle(t)
	if got := provider.calls(); got != 2 {
		t.Errorf("provider calls = %d, want 2 (burst did not coalesce)", got)
	}
}

// gatedProvider holds each fetch until the test releases it, so the test can
// act while a poll is in flight.
type gatedProvider struct {
	release chan struct{}
	mu      sync.Mutex
	callNum int
}

func (g *gatedProvider) Vendor() string { return "test" }

func (g *gatedProvider) Fetch(ctx context.Context) (*quota.Snapshot, error) {
	g.mu.Lock()
	g.callNum++
	g.mu.Unlock()
	select {
	case <-g.release:
		return okSnapshot(7), nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

func (g *gatedProvider) calls() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.callNum
}

// A click while a poll is in flight is answered by that poll. Queued instead, it
// would start a second fetch the moment the first returned, and at startup, before
// any floor exists, any click at all would.
func TestRefreshDuringAPollIsAnsweredByIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &gatedProvider{release: make(chan struct{})}
		p, h, _ := newHarness(t, provider, DefaultInterval)
		synctest.Wait()

		if !p.Refresh() {
			t.Fatal("a refresh during the first poll must be accepted")
		}
		provider.release <- struct{}{}
		if _, delay := h.nextCycle(t); delay != DefaultInterval {
			t.Errorf("delay = %v, want the configured cadence", delay)
		}
		synctest.Wait()
		if got := provider.calls(); got != 1 {
			t.Errorf("provider calls = %d, want 1: the poll in flight answers the click", got)
		}
		if p.Refresh() {
			t.Error("a refresh right after the poll that answered the last one must be rejected")
		}
	})
}

// A click accepted before a poll begins is answered by that poll: when a click
// and the timer arrive together, wait takes only one of them, and the other
// must not start a second fetch.
func TestPollAnswersARefreshAcceptedBeforeIt(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(7)}}}
		p, h := newIdleHarness(provider, DefaultInterval)
		if !p.Refresh() {
			t.Fatal("a refresh before any poll must be accepted")
		}
		h.run(t, p)

		h.nextCycle(t)
		synctest.Wait()
		if got := provider.calls(); got != 1 {
			t.Errorf("provider calls = %d, want 1: the poll answers the click accepted before it", got)
		}

		h.advance(2 * ManualRefreshFloor)
		if !p.Refresh() {
			t.Fatal("a refresh past the floor must be accepted")
		}
		h.nextCycle(t)
		synctest.Wait()
		if got := provider.calls(); got != 2 {
			t.Errorf("provider calls = %d, want 2", got)
		}
	})
}

func TestNewRaisesTooFastInterval(t *testing.T) {
	p := New(&scriptedProvider{script: []result{{snapshot: okSnapshot(1)}}}, time.Second, nil)
	if p.interval != DefaultInterval {
		t.Errorf("interval = %v, want %v: a faster-than-default cadence must be refused", p.interval, DefaultInterval)
	}
	slower := New(&scriptedProvider{script: []result{{snapshot: okSnapshot(1)}}}, time.Hour, nil)
	if slower.interval != time.Hour {
		t.Errorf("interval = %v, want 1h: a slower cadence is the caller's choice", slower.interval)
	}
}

func TestStateIsSafeUnderConcurrentReaders(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(50)}}}
	p, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	var wg sync.WaitGroup
	for range 16 {
		wg.Go(func() {
			_ = p.State()
			_ = p.Refresh()
		})
	}
	wg.Wait()
}

func TestSetIntervalGovernsTheDelayAfterTheNextPoll(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(10)}}}
	poller, h, _ := newHarness(t, provider, 10*time.Minute)

	if _, delay := h.nextCycle(t); delay != 10*time.Minute {
		t.Fatalf("first delay = %v, want the configured cadence", delay)
	}

	poller.SetInterval(20 * time.Minute)
	if got := poller.Interval(); got != 20*time.Minute {
		t.Fatalf("Interval() = %v, want the new cadence", got)
	}

	// The waiting timer is not cut short; the new cadence governs the delay
	// computed after the poll that timer releases.
	h.tick <- time.Time{}
	if _, delay := h.nextCycle(t); delay != 20*time.Minute {
		t.Errorf("delay after the change = %v, want 20m", delay)
	}
}

func TestSetIntervalEnforcesTheSameFloorAsNew(t *testing.T) {
	// The floor protects an undocumented endpoint; a settings change is not a way
	// around it.
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(10)}}}
	poller, _, _ := newHarness(t, provider, time.Hour)

	for _, tooFast := range []time.Duration{0, -time.Minute, time.Second, DefaultInterval - time.Nanosecond} {
		poller.SetInterval(tooFast)
		if got := poller.Interval(); got != DefaultInterval {
			t.Errorf("SetInterval(%v) left the cadence at %v, want the %v floor", tooFast, got, DefaultInterval)
		}
	}
	poller.SetInterval(DefaultInterval)
	if got := poller.Interval(); got != DefaultInterval {
		t.Errorf("SetInterval at exactly the floor = %v", got)
	}
}

func TestSetIntervalIsSafeAlongsideARunningPoller(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(10)}}}
	poller, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	// The UI goroutine changes the cadence while the poller reads it.
	var wg sync.WaitGroup
	wg.Add(2)
	for worker := range 2 {
		go func(worker int) {
			defer wg.Done()
			for range 200 {
				poller.SetInterval(time.Duration(10+worker) * time.Minute)
				_ = poller.Interval()
				_ = poller.State()
			}
		}(worker)
	}
	for range 3 {
		h.tick <- time.Time{}
		h.nextCycle(t)
	}
	wg.Wait()
}

// A suspended machine stops the timer's clock but not the wall clock, so a poll
// that fell due during sleep runs at the next wall-clock check after resume
// rather than after the rest of its delay.
func TestPollerCatchesUpAfterTheMachineSleeps(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(7)}, {snapshot: okSnapshot(9)}}}
	_, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	h.advance(DefaultInterval - time.Second)
	h.wake <- time.Time{}
	// A second check is only received once the first has been answered.
	h.wake <- time.Time{}
	if got := provider.calls(); got != 1 {
		t.Fatalf("provider calls = %d before the poll was due, want 1", got)
	}

	h.advance(8 * time.Hour)
	h.wake <- time.Time{}
	state, delay := h.nextCycle(t)
	if provider.calls() != 2 || state.Snapshot.Primary().(*quota.Utilization).Percent != 9 {
		t.Fatalf("an overdue poll did not run on the wall-clock check: calls = %d, state = %+v", provider.calls(), state)
	}
	if delay != DefaultInterval {
		t.Errorf("delay after the catch-up poll = %v, want the configured cadence", delay)
	}
}

// checkWake hands the poller one wall-clock check and returns once it has been
// handled: a second check is only received after the first was answered.
func (h *harness) checkWake(t *testing.T) {
	t.Helper()
	for range 2 {
		select {
		case h.wake <- time.Time{}:
		case <-time.After(2 * time.Second):
			t.Fatal("poller did not take the wall-clock check")
		}
	}
}

func (h *harness) expectNoState(t *testing.T, why string) {
	t.Helper()
	select {
	case s := <-h.states:
		t.Fatalf("%s: published %+v", why, s)
	default:
	}
}

func resettingSnapshot(observedAt, reset time.Time) *quota.Snapshot {
	return &quota.Snapshot{
		Vendor: "test", ObservedAt: observedAt,
		Meters: []quota.Meter{
			&quota.Utilization{MeterID: "test:session", Percent: 100, Reset: reset, IsActive: true},
			// Reported as already reset when read, so the figure is the new
			// window's and nothing about it lapses later.
			&quota.Utilization{MeterID: "test:weekly", Percent: 40, Reset: observedAt.Add(-time.Hour)},
		},
	}
}

func TestPollerAnnouncesAResetBetweenPollsWithoutPolling(t *testing.T) {
	start := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	provider := &scriptedProvider{script: []result{{snapshot: resettingSnapshot(start, start.Add(150*time.Second))}}}
	_, h, _ := newHarness(t, provider, DefaultInterval)
	first, _ := h.nextCycle(t)

	h.advance(time.Minute)
	h.checkWake(t)
	h.expectNoState(t, "before any window reset")

	h.advance(90 * time.Second)
	h.checkWake(t)
	select {
	case s := <-h.states:
		if s.Snapshot != first.Snapshot || !s.UpdatedAt.Equal(first.UpdatedAt) || !s.NextPollAt.Equal(first.NextPollAt) {
			t.Errorf("announced state = %+v, want the published one unchanged %+v", s, first)
		}
	default:
		t.Fatal("a window that reset before the next poll was not announced")
	}
	if got := provider.calls(); got != 1 {
		t.Errorf("provider calls = %d, want 1: announcing a reset must not poll", got)
	}
	select {
	case d := <-h.delays:
		t.Errorf("announcing a reset scheduled a poll after %v", d)
	default:
	}

	h.advance(time.Minute)
	h.checkWake(t)
	h.expectNoState(t, "a reset already announced")
}

func TestPollerLeavesAResetAfterTheNextPollToThatPoll(t *testing.T) {
	start := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	provider := &scriptedProvider{script: []result{{snapshot: resettingSnapshot(start, start.Add(DefaultInterval+30*time.Second))}}}
	_, h, _ := newHarness(t, provider, DefaultInterval)
	h.nextCycle(t)

	h.advance(DefaultInterval + time.Minute)
	h.wake <- time.Time{}
	h.nextCycle(t)
	if got := provider.calls(); got != 2 {
		t.Fatalf("provider calls = %d, want the overdue poll", got)
	}
	h.checkWake(t)
	h.expectNoState(t, "a reset the poll after it already published")
}

// The wall clock can also be set forward; the floor between unscheduled polls
// is measured on the monotonic clock, which no setting moves.
func TestOverdueHoldsTheFloorAgainstAClockSetForward(t *testing.T) {
	p := New(&scriptedProvider{script: []result{{snapshot: okSnapshot(1)}}}, DefaultInterval, nil)
	start := time.Now()
	p.state.NextPollAt = start.Round(0).Add(-time.Hour)

	p.lastPollAt = start
	if p.overdue() {
		t.Error("a poll inside ManualRefreshFloor counted as overdue")
	}
	p.lastPollAt = start.Add(-ManualRefreshFloor)
	if !p.overdue() {
		t.Error("a poll past its wall-clock time and past the floor did not count as overdue")
	}
}

// Ages are read off these instants, and the monotonic clock stops during sleep
// on macOS: kept, it would make a reading from before the night look recent.
func TestStateTimesAreWallClockInstants(t *testing.T) {
	provider := &scriptedProvider{script: []result{{snapshot: okSnapshot(1)}}}
	p := New(provider, DefaultInterval, nil)
	p.pollOnce(context.Background())

	state := p.State()
	if state.UpdatedAt != state.UpdatedAt.Round(0) || state.NextPollAt != state.NextPollAt.Round(0) {
		t.Errorf("state carries a monotonic reading: UpdatedAt %v, NextPollAt %v", state.UpdatedAt, state.NextPollAt)
	}
}
