//go:build !windows

package singleton

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// isolateLock points the guard at a per-test path so the suite does not
// contend with a real instance.
func isolateLock(t *testing.T) {
	t.Helper()
	original := lockPath
	lockPath = filepath.Join(t.TempDir(), "meterAI.lock")
	t.Cleanup(func() { lockPath = original })
}

func TestAcquireIsExclusive(t *testing.T) {
	isolateLock(t)

	release, err := Acquire()
	if err != nil {
		t.Fatalf("first Acquire: %v", err)
	}

	if _, err := Acquire(); !errors.Is(err, ErrAlreadyRunning) {
		t.Fatalf("second Acquire = %v, want ErrAlreadyRunning", err)
	}

	if err := release(); err != nil {
		t.Fatalf("release: %v", err)
	}

	// The guard must be reusable after release, so a restart is not blocked by
	// the previous run.
	second, err := Acquire()
	if err != nil {
		t.Fatalf("Acquire after release: %v", err)
	}
	if err := second(); err != nil {
		t.Errorf("second release: %v", err)
	}
}

func TestReleaseIsNotSilentOnASecondCall(t *testing.T) {
	isolateLock(t)

	release, err := Acquire()
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	if err := release(); err != nil {
		t.Fatalf("first release: %v", err)
	}
	// The doc comment requires exactly one call; a second call must still
	// report an error rather than panic on the now-closed descriptor.
	if err := release(); err == nil {
		t.Error("releasing an already-released guard silently succeeded")
	}
}

func TestAcquireReportsUnusablePath(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, path := range map[string]string{
		"parent is a file":    filepath.Join(blocker, "meterAI.lock"),
		"no config directory": "",
		"lock is a directory": t.TempDir(),
	} {
		t.Run(name, func(t *testing.T) {
			original := lockPath
			lockPath = path
			t.Cleanup(func() { lockPath = original })

			_, err := Acquire()
			if err == nil {
				t.Fatal("an unusable lock path must be an error, not a silent success")
			}
			if errors.Is(err, ErrAlreadyRunning) {
				t.Error("an I/O failure must not be reported as a running instance")
			}
		})
	}
}

// The config directory does not exist before the first launch, and the guard is
// taken before the config document is first written.
func TestAcquireCreatesTheLockDirectory(t *testing.T) {
	original := lockPath
	lockPath = filepath.Join(t.TempDir(), "meterAI", "meterAI.lock")
	t.Cleanup(func() { lockPath = original })

	release, err := Acquire()
	if err != nil {
		t.Fatalf("Acquire: %v", err)
	}
	t.Cleanup(func() { _ = release() })
	info, err := os.Stat(filepath.Dir(lockPath))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		t.Errorf("lock directory mode = %v, want no access for group or others", perm)
	}
}

func TestDefaultLockPathIsInTheConfigDirectory(t *testing.T) {
	root := t.TempDir()
	t.Setenv("HOME", root)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(root, ".config"))
	want, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if got := defaultLockPath(); filepath.Dir(filepath.Dir(got)) != want {
		t.Errorf("defaultLockPath() = %q, want a file under %q", got, want)
	}
}
