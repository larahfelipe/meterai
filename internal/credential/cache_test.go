package credential

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

// documentExpiringAt renders a credential document whose access token expires
// at the given instant.
func documentExpiringAt(t time.Time, token string) []byte {
	return testDocument(token, t.UnixMilli())
}

// newCacheOnFile returns a Cache pinned to a temp credential file plus a
// pointer to the clock it reads, so tests can move time without sleeping.
func newCacheOnFile(t *testing.T, contents []byte) (*Cache, string, *time.Time) {
	t.Helper()
	path := filepath.Join(t.TempDir(), testRel.File)
	if err := os.WriteFile(path, contents, 0o600); err != nil {
		t.Fatal(err)
	}
	clock := time.Date(2026, 7, 25, 18, 0, 0, 0, time.UTC)
	c := NewCache(path, testRel, decodeTestDocument, DefaultSkewMargin)
	c.now = func() time.Time { return clock }
	return c, path, &clock
}

func TestNewCacheDefaultsAnInvalidSkewMargin(t *testing.T) {
	for _, given := range []time.Duration{0, -time.Minute} {
		c := NewCache("", testRel, decodeTestDocument, given)
		if c.skewMargin != DefaultSkewMargin {
			t.Errorf("NewCache(skew=%v).skewMargin = %v, want the default %v", given, c.skewMargin, DefaultSkewMargin)
		}
	}
	const explicit = 10 * time.Minute
	if c := NewCache("", testRel, decodeTestDocument, explicit); c.skewMargin != explicit {
		t.Errorf("an explicit positive skew margin must be honoured, got %v", c.skewMargin)
	}
}

// A file on this host is read on every call, so a token the CLI renewed or
// replaced is used at the next poll rather than after the old one expires.
func TestCacheFollowsALocalFileTheCLIRewrites(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))

	first, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if first.AccessToken.Reveal() != "TOKEN-A" {
		t.Fatalf("unexpected token")
	}
	if c.Source() != path {
		t.Errorf("Source = %q, want %q", c.Source(), path)
	}

	if err := os.WriteFile(path, documentExpiringAt(expiry.Add(time.Hour), "TOKEN-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	second, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}
	if second.AccessToken.Reveal() != "TOKEN-B" {
		t.Errorf("cache kept a token the CLI had already replaced on disk")
	}
}

// A file inside WSL is not opened while the token in hand is fresh: that is
// the property that keeps a stopped distribution asleep between polls.
func TestCacheHoldsARemoteTokenWhileItIsFresh(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	c.remote = func(string) bool { return true }

	if _, err := c.Token(context.Background()); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if err := os.WriteFile(path, documentExpiringAt(expiry.Add(time.Hour), "TOKEN-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	held, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("second Token: %v", err)
	}
	if held.AccessToken.Reveal() != "TOKEN-A" {
		t.Errorf("cache re-read a remote file while the token was still fresh")
	}

	*clock = expiry.Add(-time.Minute)
	renewed, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("Token near expiry: %v", err)
	}
	if renewed.AccessToken.Reveal() != "TOKEN-B" {
		t.Errorf("cache did not re-read a remote file once the token neared expiry")
	}
}

// A token the vendor turned down is not offered again: the next call reads the
// file, where the CLI may already have written its replacement.
func TestCacheReadsAgainAfterTheVendorRejectsTheToken(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	c.remote = func(string) bool { return true }

	rejected, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if err := os.WriteFile(path, documentExpiringAt(expiry.Add(time.Hour), "TOKEN-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	c.Reject(rejected)

	got, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("Token after a rejection: %v", err)
	}
	if got.AccessToken.Reveal() != "TOKEN-B" {
		t.Errorf("cache offered the rejected token again")
	}

	// A rejection of a token already replaced leaves the replacement alone.
	c.Reject(rejected)
	if c.current != got {
		t.Error("rejecting a superseded token dropped the current one")
	}
}

// The generation moves only when a read brings a different token, which is
// what the account document beside it is re-read on.
func TestGenerationCountsTokenChangesOnly(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	if c.Generation() != 0 {
		t.Fatalf("Generation = %d before any read", c.Generation())
	}

	for range 3 {
		if _, err := c.Token(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	if got := c.Generation(); got != 1 {
		t.Errorf("Generation = %d after re-reading one unchanged token, want 1", got)
	}

	if err := os.WriteFile(path, documentExpiringAt(expiry.Add(time.Hour), "TOKEN-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := c.Generation(); got != 2 {
		t.Errorf("Generation = %d after the token changed, want 2", got)
	}

	// An expired token is dropped, but reading it back again is no change.
	*clock = expiry.Add(2 * time.Hour)
	for range 2 {
		if _, err := c.Token(context.Background()); err == nil {
			t.Fatal("an expired token must be reported")
		}
	}
	if got := c.Generation(); got != 2 {
		t.Errorf("Generation = %d after re-reading an expired token, want 2", got)
	}
}

func TestCacheReloadsWhenTokenNearsExpiry(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 18, 30, 0, 0, time.UTC)
	c, path, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-OLD"))

	if _, err := c.Token(context.Background()); err != nil {
		t.Fatalf("first Token: %v", err)
	}

	// The CLI renews the token on disk.
	renewed := time.Date(2026, 7, 26, 2, 0, 0, 0, time.UTC)
	if err := os.WriteFile(path, documentExpiringAt(renewed, "TOKEN-NEW"), 0o600); err != nil {
		t.Fatal(err)
	}
	// Advance to inside the skew margin of the old expiry.
	*clock = expiry.Add(-time.Minute)

	got, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("Token after expiry: %v", err)
	}
	if got.AccessToken.Reveal() != "TOKEN-NEW" {
		t.Errorf("cache served a stale token past the skew margin")
	}
}

func TestCacheReportsExpiredWhenDiskCopyIsAlsoStale(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 18, 30, 0, 0, time.UTC)
	c, _, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-OLD"))
	*clock = expiry.Add(time.Hour)

	_, err := c.Token(context.Background())
	var f *Failure
	if !errors.As(err, &f) || f.Kind != Expired {
		t.Fatalf("want Expired failure, got %v", err)
	}
	if IsAbsent(err) {
		t.Error("an expired token must not be treated as a skippable candidate")
	}
}

// An access token no call site may use is exposure held for the life of the
// process: the cache reports the expiry and keeps nothing.
func TestCacheRetainsNoSecretItCannotUse(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 18, 30, 0, 0, time.UTC)
	c, path, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))

	if _, err := c.Token(context.Background()); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	if c.current == nil {
		t.Fatal("a usable token must be cached")
	}

	*clock = expiry.Add(time.Hour)
	if _, err := c.Token(context.Background()); err == nil {
		t.Fatal("an expired token on disk must be reported")
	}
	if c.current != nil {
		t.Errorf("cache held %v past the point any caller could use it", c.current.ExpiresAt)
	}
	// The path survives the expiry: it is what locates the CLI's own documents,
	// and the account behind a dead credential is still the one being described.
	if c.Source() != path {
		t.Errorf("Source = %q, want %q", c.Source(), path)
	}

	// A renewal on disk is picked up with nothing stale in the way.
	renewed := time.Date(2026, 7, 26, 6, 0, 0, 0, time.UTC)
	if err := os.WriteFile(path, documentExpiringAt(renewed, "TOKEN-B"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("Token after renewal: %v", err)
	}
	if got.AccessToken.Reveal() != "TOKEN-B" {
		t.Errorf("cache did not pick up the renewed token")
	}
}

func TestCacheSurvivesTransientSourceOutage(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, clock := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))

	if _, err := c.Token(context.Background()); err != nil {
		t.Fatalf("first Token: %v", err)
	}
	// The WSL distro stops: the file becomes unreachable.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Move inside the skew margin so a reload is attempted and fails, while
	// the token itself is still genuinely valid for another minute.
	*clock = expiry.Add(-time.Minute)

	got, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("outage with a still-valid token must not fail the poll: %v", err)
	}
	if got.AccessToken.Reveal() != "TOKEN-A" {
		t.Errorf("unexpected token")
	}

	// Once the token is genuinely dead, the outage must surface.
	*clock = expiry.Add(time.Minute)
	if _, err := c.Token(context.Background()); err == nil {
		t.Error("a dead token plus an unreachable source must be an error")
	}
}

// Source is read by the UI on every menu update, while the lock it used to take
// is held for the whole of a reload — which on Windows can mean starting a
// stopped WSL distribution. It must answer regardless.
func TestSourceDoesNotWaitOnAnInFlightReload(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, path, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	if _, err := c.Token(context.Background()); err != nil {
		t.Fatalf("first Token: %v", err)
	}

	// Stand in for a reload in progress: Token holds this lock across the whole
	// of Discover.
	c.mu.Lock()
	defer c.mu.Unlock()

	answered := make(chan string, 1)
	go func() { answered <- c.Source() }()
	select {
	case got := <-answered:
		if got != path {
			t.Errorf("Source = %q, want %q", got, path)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Source blocked behind the reload lock")
	}
}

// stalledSource's decode blocks until release is closed, like a hung transport.
type stalledSource struct {
	release chan struct{}
	mu      sync.Mutex
	reads   int
}

func (s *stalledSource) decode(raw []byte, path string) (*Credentials, error) {
	s.mu.Lock()
	s.reads++
	s.mu.Unlock()
	<-s.release
	return decodeTestDocument(raw, path)
}

func (s *stalledSource) count() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

// A hung read costs one poll, not the poller, and is never started twice.
func TestTokenGivesUpOnAReadThatDoesNotAnswer(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, _, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	source := &stalledSource{release: make(chan struct{})}
	c.decode = source.decode
	var waited []time.Duration
	expire := make(chan time.Time)
	close(expire)
	c.after = func(d time.Duration) <-chan time.Time {
		waited = append(waited, d)
		return expire
	}
	t.Cleanup(func() {
		select {
		case <-source.release:
		default:
			close(source.release)
		}
	})

	for poll := 1; poll <= 2; poll++ {
		_, err := c.Token(context.Background())
		var failure *Failure
		if !errors.As(err, &failure) || failure.Kind != Unreadable || !errors.Is(err, errReadTimedOut) {
			t.Fatalf("poll %d: err = %v, want an Unreadable timeout", poll, err)
		}
	}
	if len(waited) != 2 || waited[0] != readTimeout {
		t.Errorf("waits = %v, want two of %v", waited, readTimeout)
	}
	deadline := time.Now().Add(5 * time.Second)
	for source.count() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	if got := source.count(); got != 1 {
		t.Fatalf("reads = %d, want the one stalled read and no other", got)
	}

	// The in-flight read is the one that answers.
	close(source.release)
	c.after = func(time.Duration) <-chan time.Time { return nil }
	got, err := c.Token(context.Background())
	if err != nil {
		t.Fatalf("Token after recovery: %v", err)
	}
	if got.AccessToken.Reveal() != "TOKEN-A" {
		t.Error("unexpected token")
	}
	if source.count() != 1 {
		t.Errorf("reads = %d, want the recovered read reused rather than repeated", source.count())
	}
}

func TestTokenStopsWaitingWhenItsContextEnds(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, _, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))
	source := &stalledSource{release: make(chan struct{})}
	c.decode = source.decode
	c.after = func(time.Duration) <-chan time.Time { return nil }
	t.Cleanup(func() { close(source.release) })

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := c.Token(ctx); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
}

func TestCacheIsConcurrencySafe(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, _, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))

	const goroutines = 16
	var wg sync.WaitGroup
	wg.Add(goroutines)
	for range goroutines {
		go func() {
			defer wg.Done()
			if _, err := c.Token(context.Background()); err != nil {
				t.Errorf("concurrent Token: %v", err)
			}
			_ = c.Source()
		}()
	}
	wg.Wait()
}

// A source on this platform is always local, so nothing that reads the documents
// beside it has a reason to hold back.
func TestSourceIsRemoteOnTheDevelopmentHost(t *testing.T) {
	expiry := time.Date(2026, 7, 25, 23, 0, 0, 0, time.UTC)
	c, _, _ := newCacheOnFile(t, documentExpiringAt(expiry, "TOKEN-A"))

	if c.SourceIsRemote() {
		t.Error("SourceIsRemote = true before any path was resolved")
	}
	if _, err := c.Token(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.SourceIsRemote() {
		t.Error("a path on this host's own filesystem must not read as remote")
	}
}
