package credential

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"time"
)

// Cache is the CredentialSource the providers consume. It exists to decouple
// poll cadence from filesystem access: the access token lives for hours, so
// re-reading the file on every poll would wake a stopped WSL distro every few
// minutes for no benefit. The file is re-read only when the cached token
// approaches expiry, or when it was never read at all.
//
// INV: mu guards current and reading, and Token is their only mutator; the cache
// is safe for concurrent use by the poller and by a user-triggered manual
// refresh. resolvedPath is atomic rather than guarded because Source must answer
// while a reload holds mu — see Source.
type Cache struct {
	mu sync.Mutex
	// current is the last successfully parsed credential set, or nil.
	current *Credentials
	// reading carries the result of a reload that outlived its wait; nil when none runs.
	reading chan reloadResult
	// resolvedPath is the path current came from. Re-reading it directly skips
	// the wsl.exe distro enumeration on the common path.
	resolvedPath atomic.Pointer[string]

	configuredPath string
	rel            RelPath
	decode         Decoder
	skewMargin     time.Duration
	// now and after are injected for deterministic tests.
	now   func() time.Time
	after func(time.Duration) <-chan time.Time
}

type reloadResult struct {
	creds *Credentials
	err   error
}

// DefaultSkewMargin is the headroom applied to token expiry. It absorbs clock
// drift between this host and the vendor's edge, and the round-trip time of a
// poll issued just before the boundary.
const DefaultSkewMargin = 5 * time.Minute

// readTimeout bounds the wait for the credential file: a read over \\wsl.localhost
// can hang in the kernel, where it cannot be cancelled. It exceeds the 12 s WSL
// listing bound and stays well under the 300 s poll floor.
const readTimeout = 30 * time.Second

var errReadTimedOut = errors.New("the credential file did not answer in time")

// NewCache builds a Cache for one vendor's credential file. configuredPath may
// be empty, in which case discovery falls back to the platform's candidate
// list built from rel. decode turns that vendor's on-disk bytes into
// Credentials.
func NewCache(configuredPath string, rel RelPath, decode Decoder, skewMargin time.Duration) *Cache {
	if skewMargin <= 0 {
		skewMargin = DefaultSkewMargin
	}
	return &Cache{configuredPath: configuredPath, rel: rel, decode: decode, skewMargin: skewMargin, now: time.Now, after: time.After}
}

// Token returns credentials usable now, re-reading from disk when the cached
// copy is stale. A stale cache plus an unreadable source is reported as
// Unreadable with the cached value discarded only if the fresh read succeeded,
// so a transient WSL outage cannot silently downgrade a usable token.
func (c *Cache) Token(ctx context.Context) (*Credentials, error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.current != nil && c.current.IsUsableAt(c.now(), c.skewMargin) {
		return c.current, nil
	}

	fresh, err := c.reloadWithin(ctx)
	if err != nil {
		if c.current != nil {
			// The source is momentarily unavailable (distro stopped, UNC
			// hiccup) but the cached token has not yet expired hard: prefer it
			// over failing the poll.
			if c.current.IsUsableAt(c.now(), 0) {
				return c.current, nil
			}
		}
		return nil, err
	}

	// The path is recorded even for a token that turns out to be unusable: it is
	// what locates the CLI's own documents, and the account behind an expired
	// credential is still the account this app is describing.
	source := fresh.Source
	c.resolvedPath.Store(&source)

	if !fresh.IsUsableAt(c.now(), c.skewMargin) {
		// Nothing here can authenticate a request, and an access token no call
		// site may use is exposure held for the life of the process: the previous
		// one is dropped rather than joined by a second dead secret.
		c.current = nil
		// The message names no CLI. This package serves every vendor, and the
		// command that renews a given credential is that vendor's own: it travels
		// to the user through quota.FetchError.RenewHint, which the provider sets
		// (§3.2). Naming one here would tell an OpenAI user to run the Claude CLI.
		return nil, &Failure{Kind: Expired, Path: fresh.Source,
			Err: errors.New("the credential file on disk holds an expired access token; renew it with the CLI that wrote it")}
	}
	c.current = fresh
	return fresh, nil
}

// reloadWithin waits at most readTimeout for reload. One that outlives the wait
// is reused by the next call rather than restarted, so a hung source holds one
// goroutine. The caller holds c.mu.
func (c *Cache) reloadWithin(ctx context.Context) (*Credentials, error) {
	if c.reading == nil {
		done := make(chan reloadResult, 1)
		c.reading = done
		go func() {
			creds, err := c.reload(ctx)
			done <- reloadResult{creds, err}
		}()
	}
	select {
	case r := <-c.reading:
		c.reading = nil
		return r.creds, r.err
	case <-c.after(readTimeout):
		return nil, &Failure{Kind: Unreadable, Path: c.Source(), Err: errReadTimedOut}
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// reload reads the previously resolved path first, falling back to full
// discovery when that path no longer yields credentials (distro renamed, user
// re-installed the CLI elsewhere, distribution not running).
func (c *Cache) reload(ctx context.Context) (*Credentials, error) {
	if path := c.Source(); path != "" {
		if fresh, err := loadWithoutBoot(ctx, path, c.decode); err == nil {
			return fresh, nil
		}
	}
	return Discover(ctx, c.configuredPath, c.rel, c.decode)
}

// Source reports the path currently in use, or "" before the first successful
// read. It is the only way to tell which of several candidate paths won.
//
// It deliberately takes no lock. The UI reads it on every menu update to decide
// which installation it is describing, while the reload holding mu can take as
// long as starting a stopped WSL distribution; blocking the UI behind that would
// leave the tray unresponsive for as long as discovery runs.
func (c *Cache) Source() string {
	if path := c.resolvedPath.Load(); path != nil {
		return *path
	}
	return ""
}

// SourceIsRemote reports whether the resolved credential file is served by
// another operating system rather than by this one's own filesystem.
//
// It exists so that a reader of the documents beside that file can tell a read
// that costs an open from one that can cost the boot of a stopped WSL
// distribution, without learning what WSL is: the two are the same call and
// differ only in price, and a price that large is the caller's decision to make.
// It takes no lock, for the same reason Source does not.
func (c *Cache) SourceIsRemote() bool { return isRemoteSource(c.Source()) }
