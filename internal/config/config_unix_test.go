//go:build unix

package config

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// Opening a FIFO blocks until a writer appears, so it is refused before the open.
func TestLoadRefusesAFIFOWithoutBlocking(t *testing.T) {
	path := filepath.Join(t.TempDir(), fileName)
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}

	done := make(chan error, 1)
	go func() {
		_, err := Load(path)
		done <- err
	}()
	select {
	case err := <-done:
		if err == nil {
			t.Fatal("a FIFO at the config path must be refused")
		}
	case <-time.After(5 * time.Second):
		// Unblock the stuck open so the goroutine can finish.
		if writer, err := os.OpenFile(path, os.O_WRONLY, 0); err == nil {
			_ = writer.Close()
		}
		t.Fatal("Load blocked on a FIFO")
	}
}

// A link planted at the fixed temporary name is replaced, never written through.
func TestSaveDoesNotWriteThroughALinkAtTheTemporaryName(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, fileName)
	victim := filepath.Join(t.TempDir(), "victim")
	const original = "untouched"
	if err := os.WriteFile(victim, []byte(original), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(victim, path+".tmp"); err != nil {
		t.Fatal(err)
	}

	if err := Save(path, Default()); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if got, err := os.ReadFile(victim); err != nil || string(got) != original {
		t.Errorf("link target = %q (err %v), want %q", got, err, original)
	}
	if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
		t.Errorf("config is not a regular file after Save (err %v)", err)
	}
}
