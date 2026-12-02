//go:build !windows

package credential

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// On macOS and on the Linux development host the credential file is reachable
// directly under $HOME. locate_windows.go adds the WSL candidates.

// Origin records how a candidate path was derived.
type Origin uint8

const (
	// OriginConfigured: explicit path from the user's config file.
	OriginConfigured Origin = iota + 1
	// OriginNativeHome: the vendor's RelPath under $HOME, on the local filesystem.
	OriginNativeHome
)

// Candidate is one place credentials may live. It carries no distribution name:
// nothing on this platform is reached through another operating system, which is
// the whole of what the Windows build needs that field for.
type Candidate struct {
	Path   string
	Origin Origin
}

// isRemoteSource reports whether opening a path can cost more than an open.
// Nothing on this platform is reached through another operating system, so the
// price is always the same.
func isRemoteSource(string) bool { return false }

// loadWithoutBoot is Load: no file here is served by a virtual machine.
func loadWithoutBoot(_ context.Context, path string, decode Decoder) (*Credentials, error) {
	return Load(path, decode)
}

// Candidates returns probe paths in decreasing order of confidence.
func Candidates(_ context.Context, configuredPath string, rel RelPath) ([]Candidate, error) {
	var out []Candidate
	if configuredPath != "" {
		out = append(out, Candidate{Path: configuredPath, Origin: OriginConfigured})
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return out, &Failure{Kind: Absent, Path: "", Err: err}
	}
	return append(out, Candidate{
		Path:   filepath.Join(home, rel.Dir, rel.File),
		Origin: OriginNativeHome,
	}), nil
}

// Discover returns the first candidate that yields valid credentials.
func Discover(ctx context.Context, configuredPath string, rel RelPath, decode Decoder) (*Credentials, error) {
	// An explicitly configured path is authoritative. Falling back to another
	// candidate would silently monitor a different account than the one the
	// user pinned, with no visible difference in the UI.
	if configuredPath != "" {
		return Load(configuredPath, decode)
	}
	candidates, enumErr := Candidates(ctx, configuredPath, rel)
	if creds, err := firstLoadable(candidates, decode); creds != nil || err != nil {
		return creds, err
	}
	if enumErr != nil {
		return nil, enumErr
	}
	return nil, &Failure{Kind: Absent, Path: "", Err: errors.New("no candidate path holds CLI credentials")}
}
