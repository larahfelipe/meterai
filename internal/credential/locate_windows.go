//go:build windows

package credential

import (
	"bytes"
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"golang.org/x/sys/windows"
)

// Origin records how a candidate path was derived. It is what the containment
// test asserts against: a WSL-derived path must stay inside the distribution it
// names, and that check needs to know which candidates came from a filesystem
// this app does not own.
type Origin uint8

const (
	// OriginConfigured: explicit path from the user's config file.
	OriginConfigured Origin = iota + 1
	// OriginNativeWindows: the vendor's RelPath under %USERPROFILE%, on the
	// Windows filesystem.
	OriginNativeWindows
	// OriginWSL: reached over the \\wsl.localhost 9P transport.
	OriginWSL
)

// Candidate is one place credentials may live.
type Candidate struct {
	Path   string
	Origin Origin
	// Distro is set only when Origin is OriginWSL.
	Distro string
}

// wslExeName is the launcher the WSL optional component installs in the system
// directory. It is never resolved through PATH: a PATH lookup starts whichever
// executable of that name comes first, so any directory ahead of System32 that is
// writable by something other than an administrator becomes a way to have this
// process launch a program of someone else's choosing.
const wslExeName = "wsl.exe"

// wslListRunningArgs is the only argument list wsl.exe gets. It starts no
// distribution, and only the running ones it lists are ever read.
var wslListRunningArgs = [...]string{"--list", "--running", "--quiet"}

const (
	// wslEnumTimeout bounds the listing; a hang here means the WSL service is wedged.
	wslEnumTimeout = 10 * time.Second
	// wslPipeGrace bounds Wait once wsl.exe exits, should a descendant hold its pipes.
	wslPipeGrace = 2 * time.Second
)

// systemDistros are shipped by other products and never contain a user's CLI
// state.
var systemDistros = map[string]struct{}{
	"docker-desktop":       {},
	"docker-desktop-data":  {},
	"rancher-desktop":      {},
	"rancher-desktop-data": {},
}

var errDistroStopped = errors.New("the WSL distribution serving this file is not running")

// localCandidates returns the probe paths on this host's own filesystem, most
// confident first.
func localCandidates(configuredPath string, rel RelPath) []Candidate {
	var out []Candidate
	if configuredPath != "" {
		out = append(out, Candidate{Path: configuredPath, Origin: OriginConfigured})
	}
	if profile := os.Getenv("USERPROFILE"); profile != "" {
		out = append(out, Candidate{
			Path:   filepath.Join(profile, rel.Dir, rel.File),
			Origin: OriginNativeWindows,
		})
	}
	return out
}

// wslCandidates returns the probe paths inside every running distribution.
//
// Nothing is executed inside a distribution. Its home directories are read over
// the same \\wsl.localhost transport the credential is read through, which is
// why an unusual home location is out of reach and the credentialPath setting is
// the answer for it.
func wslCandidates(ctx context.Context, rel RelPath) ([]Candidate, error) {
	distros, err := runningDistros(ctx)
	if err != nil {
		return nil, err
	}
	var out []Candidate
	for _, d := range distros {
		if _, isSystem := systemDistros[strings.ToLower(d)]; isSystem {
			continue
		}
		for _, path := range wslCredentialPaths(wslUNCRoot+`\`+d, rel, readDirNames) {
			out = append(out, Candidate{Path: path, Origin: OriginWSL, Distro: d})
		}
	}
	return out, nil
}

// isRemoteSource reports whether a path is served by a WSL distribution, and so
// whether opening it can cost the boot of a stopped one rather than an open.
func isRemoteSource(path string) bool {
	_, remote := wslDistroOf(path)
	return remote
}

func readDirNames(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(entries))
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, nil
}

// Discover returns the first candidate that yields valid credentials. Absent
// and unreadable candidates are skipped; a malformed or incomplete file is
// returned immediately, because silently falling through would mask a CLI
// schema change behind a stale secondary source.
//
// The native file is probed first, so wsl.exe never starts on a host that has it,
// and a broken WSL installation degrades discovery rather than blocking it.
func Discover(ctx context.Context, configuredPath string, rel RelPath, decode Decoder) (*Credentials, error) {
	// An explicitly configured path is authoritative. Falling back to another
	// candidate would silently monitor a different account than the one the
	// user pinned, with no visible difference in the UI.
	if configuredPath != "" {
		return loadWithoutBoot(ctx, configuredPath, decode)
	}
	if creds, err := firstLoadable(localCandidates("", rel), decode); creds != nil || err != nil {
		return creds, err
	}
	candidates, enumErr := wslCandidates(ctx, rel)
	if creds, err := firstLoadable(candidates, decode); creds != nil || err != nil {
		return creds, err
	}
	if enumErr != nil {
		return nil, enumErr
	}
	return nil, &Failure{Kind: Absent, Path: "", Err: errors.New("no candidate path holds CLI credentials; configure the path manually")}
}

// loadWithoutBoot is Load, except that a file in a distribution that is not
// running is reported Unreadable instead of opened.
func loadWithoutBoot(ctx context.Context, path string, decode Decoder) (*Credentials, error) {
	if distro, remote := wslDistroOf(path); remote {
		running, err := runningDistros(ctx)
		if err != nil {
			return nil, err
		}
		if !isRunning(distro, running) {
			return nil, &Failure{Kind: Unreadable, Path: path, Err: errDistroStopped}
		}
	}
	return Load(path, decode)
}

func runningDistros(ctx context.Context) ([]string, error) {
	raw, err := runWSL(ctx, wslEnumTimeout, wslListRunningArgs[:]...)
	if err != nil {
		return nil, err
	}
	return parseDistroList(raw), nil
}

// wslExecutable names the launcher by its absolute path under the real system
// directory, which is what keeps a PATH entry from deciding what this process
// executes. A host where the system directory cannot even be resolved has
// nothing to enumerate, so the failure degrades discovery to the Windows-native
// candidate rather than falling back to a search.
func wslExecutable() (string, error) {
	system32, err := windows.GetSystemDirectory()
	if err != nil {
		return "", err
	}
	return filepath.Join(system32, wslExeName), nil
}

func runWSL(ctx context.Context, timeout time.Duration, args ...string) (string, error) {
	executable, err := wslExecutable()
	if err != nil {
		return "", &Failure{Kind: Unreadable, Path: wslExeName, Err: err}
	}

	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	cmd := exec.CommandContext(ctx, executable, args...)
	// Otherwise the console program gets a window of its own, flashing on every listing.
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	cmd.WaitDelay = wslPipeGrace
	// WSL_UTF8 makes wsl.exe emit UTF-8 (WSL >= 0.64.0). decodeWSLOutput still
	// handles UTF-16LE so that older builds keep working.
	cmd.Env = append(os.Environ(), "WSL_UTF8=1")
	stdout := &boundedBuffer{limit: maxWSLOutputBytes}
	stderr := &boundedBuffer{limit: maxWSLOutputBytes}
	cmd.Stdout = stdout
	cmd.Stderr = stderr
	if err := cmd.Run(); err != nil {
		return "", &Failure{Kind: Unreadable, Path: wslExeName + " " + strings.Join(args, " "),
			Err: errors.New(err.Error() + ": " + decodeWSLOutput(stderr.Bytes()))}
	}
	return decodeWSLOutput(stdout.Bytes()), nil
}

// decodeWSLOutput normalizes wsl.exe output, which is UTF-16LE on builds that
// predate WSL_UTF8 support and UTF-8 afterwards. Detection is by NUL byte:
// valid UTF-8 text never contains one, while UTF-16LE ASCII is half NULs.
func decodeWSLOutput(b []byte) string {
	b = bytes.TrimPrefix(b, []byte{0xEF, 0xBB, 0xBF})
	if !bytes.ContainsRune(b, 0) {
		return strings.ReplaceAll(string(b), "\r\n", "\n")
	}
	b = bytes.TrimPrefix(b, []byte{0xFF, 0xFE})
	units := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		units = append(units, uint16(b[i])|uint16(b[i+1])<<8)
	}
	s := string(utf16.Decode(units))
	if !utf8.ValidString(s) {
		return ""
	}
	return strings.ReplaceAll(s, "\r\n", "\n")
}
