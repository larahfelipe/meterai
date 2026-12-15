//go:build darwin && cgo

package tray

/*
#cgo CFLAGS: -fobjc-arc
#cgo LDFLAGS: -framework Cocoa
#include "tray_darwin.h"
*/
import "C"

import (
	"bytes"
	"context"
	"errors"
	"image/png"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"github.com/larahfelipe/meterai/internal/quota"
	"github.com/larahfelipe/meterai/internal/trayicon"
)

// AppKit takes calls on the process's main thread only, and the main goroutine
// stays there only when locked before main runs.
func init() { runtime.LockOSThread() }

// running is touched on the main thread only; Run is called once per process.
var running *statusItem

type statusItem struct {
	*session
	actions       []action
	iconBits      []byte
	updatePending atomic.Bool
}

// Run draws the menu bar item and blocks in the AppKit event loop until ctx is
// cancelled or Quit is chosen. It must be called from the main goroutine.
func Run(ctx context.Context, wiring Wiring) error {
	if !C.mtOpen() {
		return errors.New("tray: Run must be called from the main goroutine")
	}
	item := &statusItem{session: newSession(wiring)}
	running = item
	defer func() { running = nil }()

	stopForwarder := item.forward(ctx, wiring.Updates)
	defer stopForwarder()
	item.show()
	C.mtRun()
	return ctx.Err()
}

func (s *statusItem) forward(ctx context.Context, updates <-chan struct{}) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				C.mtPostStop()
				return
			case <-updates:
				if s.updatePending.CompareAndSwap(false, true) {
					C.mtPostUpdate()
				}
			}
		}
	})
	return func() {
		close(done)
		wg.Wait()
	}
}

//export goUpdate
func goUpdate() {
	s := running
	if s == nil {
		return
	}
	s.updatePending.Store(false)
	s.session.pollUpdated()
	s.show()
}

//export goMenuNeedsUpdate
func goMenuNeedsUpdate(menu C.uintptr_t) {
	s := running
	if s == nil {
		return
	}
	s.actions = s.actions[:0]
	s.fill(menu, s.session.menu(s.session.subscriptions(), time.Now()))
}

//export goMenuChosen
func goMenuChosen(tag C.long) {
	s := running
	if s == nil || tag < 1 || int(tag) > len(s.actions) {
		return
	}
	if s.session.perform(s.actions[tag-1]) {
		C.mtStop()
		return
	}
	s.show()
}

// fill gives each command a tag one past its index in actions, since an
// untagged item reads as zero.
func (s *statusItem) fill(menu C.uintptr_t, items []menuItem) {
	for _, item := range items {
		if item.kind == separator {
			C.mtMenuAddSeparator(menu)
			continue
		}
		var tag int
		if item.kind == command || item.kind == choice {
			s.actions = append(s.actions, item.action)
			tag = len(s.actions)
		}
		label, value := MenuRowColumns(item.row)
		opened := C.mtMenuAddItem(menu,
			cText(label), C.long(len(label)), cText(value), C.long(len(value)),
			nativeKind(item.kind), C.long(tag), C.bool(item.checked))
		if item.kind == submenu {
			s.fill(opened, item.children)
		}
	}
	C.mtMenuAlignColumns(menu)
}

func nativeKind(kind itemKind) C.int {
	switch kind {
	case command:
		return C.mtCommand
	case choice:
		return C.mtChoice
	case submenu:
		return C.mtSubmenu
	default:
		return C.mtReadout
	}
}

func (s *statusItem) show() {
	active := s.session.subscriptions().Active()
	now := time.Now()
	s.setIcon(s.session.presenter.IconState(active, now))
	tip := s.session.presenter.Tooltip(active, now)
	C.mtSetTooltip(cText(tip), C.long(len(tip)))
}

// setIcon keeps the previous icon on screen when a new one cannot be drawn.
func (s *statusItem) setIcon(percent float64, level quota.Severity, stale bool) {
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, trayicon.Image(percent, level, stale)); err != nil {
		return
	}
	icon := encoded.Bytes()
	if bytes.Equal(icon, s.iconBits) || !bool(C.mtSetIcon(unsafe.Pointer(&icon[0]), C.long(len(icon)))) {
		return
	}
	s.iconBits = icon
}

// cText lends C a string's bytes for the duration of one call; the C side
// copies them before returning.
func cText(s string) *C.char {
	return (*C.char)(unsafe.Pointer(unsafe.StringData(s)))
}
