package main

import (
	"strings"

	"golang.org/x/sys/windows"

	"github.com/larahfelipe/meterai/internal/buildinfo"
)

// reportFatal shows a startup failure in a dialog: the GUI-subsystem build has no stderr.
func reportFatal(err error) {
	// UTF16PtrFromString rejects a NUL.
	text, convErr := windows.UTF16PtrFromString(strings.ReplaceAll(err.Error(), "\x00", ""))
	if convErr != nil {
		return
	}
	caption, convErr := windows.UTF16PtrFromString(buildinfo.Name)
	if convErr != nil {
		return
	}
	_, _ = windows.MessageBox(0, text, caption, windows.MB_OK|windows.MB_ICONERROR|windows.MB_SETFOREGROUND)
}
