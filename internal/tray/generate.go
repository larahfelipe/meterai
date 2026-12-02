package tray

// Not in syscall_windows.go, so that go generate runs on the host that
// cross-compiles the Windows binary.
//go:generate go run golang.org/x/sys/windows/mkwinsyscall -output zsyscall_windows.go syscall_windows.go
