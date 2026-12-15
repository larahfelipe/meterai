package tray

import (
	"bytes"
	"context"
	"fmt"
	"runtime"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/larahfelipe/meterai/internal/quota"
	"github.com/larahfelipe/meterai/internal/trayicon"
)

const (
	wmTrayCallback = wmApp + 1
	wmPollUpdate   = wmApp + 2
	wmStop         = wmApp + 3

	// notifyIconID never changes: the shell remembers where the user placed the
	// icon by executable path and this identifier.
	notifyIconID = 1

	windowClassName = AppName + ".NotifyIcon"

	// defaultSmallIconEdge is SM_CXSMICON at 100% scaling.
	defaultSmallIconEdge = trayicon.MinEdge
)

// running is the state the window procedure drives; Run is called once per
// process, on the one thread that touches it.
var running *shell

// NewCallback slots are never released and the runtime caps their number.
var wndProcCallback = sync.OnceValue(func() uintptr { return windows.NewCallback(wndProc) })

type shell struct {
	session *session

	instance       windows.Handle
	className      *uint16
	hwnd           windows.HWND
	taskbarCreated uint32
	// anchored is whether the anchor the shell sends is in the coordinate space
	// TrackPopupMenuEx reads, which holds only for a per-monitor aware process.
	anchored bool

	iconEdge  int32
	icon      windows.Handle
	iconBits  []byte
	versioned bool
	// shown and tip are what the last show drew. Every change of state, of a
	// setting or of a CLI document reaches show, so shown is current between them.
	shown Subscription
	tip   string

	menuOpen       bool
	closeRequested bool
	closing        bool
	cancelled      bool

	updatePending atomic.Bool
	stopForwarder func()
}

// Run shows the notification-area icon and runs its message loop until the
// user quits or ctx is cancelled. It must be called from the main goroutine
// (§3.12): a window, its queue and its menus belong to the thread that
// created them.
func Run(ctx context.Context, wiring Wiring) error {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()

	s := &shell{session: newSession(wiring)}
	// Unavailable before Windows 10 1703, where the process stays DPI-unaware
	// and menus open at the cursor instead.
	s.anchored = setProcessDpiAwarenessContext(dpiAwarenessContextPerMonitorV2) == nil

	if err := s.open(); err != nil {
		return err
	}
	defer s.release()

	s.stopForwarder = s.forward(ctx, wiring.Updates)
	s.show()
	if err := s.loop(); err != nil {
		return err
	}
	if s.cancelled {
		return ctx.Err()
	}
	return nil
}

// open creates a hidden top-level window rather than a message-only one,
// because only a top-level window receives the TaskbarCreated broadcast.
func (s *shell) open() error {
	if err := windows.GetModuleHandleEx(windows.GET_MODULE_HANDLE_EX_FLAG_UNCHANGED_REFCOUNT, nil, &s.instance); err != nil {
		return fmt.Errorf("module handle: %w", err)
	}
	className, err := windows.UTF16PtrFromString(windowClassName)
	if err != nil {
		return err
	}
	title, err := windows.UTF16PtrFromString(AppName)
	if err != nil {
		return err
	}
	taskbarCreated, err := windows.UTF16PtrFromString("TaskbarCreated")
	if err != nil {
		return err
	}

	class := wndClassEx{
		size:      uint32(unsafe.Sizeof(wndClassEx{})),
		wndProc:   wndProcCallback(),
		instance:  s.instance,
		className: className,
	}
	if _, err := registerClassEx(&class); err != nil {
		return fmt.Errorf("register window class: %w", err)
	}
	s.className = className

	if s.taskbarCreated, err = registerWindowMessage(taskbarCreated); err != nil {
		_ = unregisterClass(s.className, s.instance)
		return fmt.Errorf("register TaskbarCreated: %w", err)
	}

	running = s
	hwnd, err := createWindowEx(0, className, title, wsOverlapped, 0, 0, 0, 0, 0, 0, s.instance, 0)
	if err != nil {
		running = nil
		_ = unregisterClass(s.className, s.instance)
		return fmt.Errorf("create window: %w", err)
	}
	s.hwnd = hwnd

	s.iconEdge = getSystemMetrics(smCxSmIcon)
	if s.iconEdge <= 0 {
		s.iconEdge = defaultSmallIconEdge
	}
	return nil
}

func (s *shell) release() {
	if s.stopForwarder != nil {
		s.stopForwarder()
	}
	if !s.closing {
		s.closing = true
		_ = destroyWindow(s.hwnd)
	}
	if s.icon != 0 {
		_ = destroyIcon(s.icon)
		s.icon = 0
	}
	_ = unregisterClass(s.className, s.instance)
	running = nil
}

// forward relays poll signals and cancellation to the UI thread as posted
// messages. It never waits on the UI thread, so the UI thread may wait on it.
func (s *shell) forward(ctx context.Context, updates <-chan struct{}) (stop func()) {
	done := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for {
			select {
			case <-done:
				return
			case <-ctx.Done():
				_ = postMessage(s.hwnd, wmStop, 0, 0)
				return
			case <-updates:
				// One queued signal covers any that follow, since drawing re-reads
				// the newest state.
				if s.updatePending.CompareAndSwap(false, true) {
					if postMessage(s.hwnd, wmPollUpdate, 0, 0) != nil {
						s.updatePending.Store(false)
					}
				}
			}
		}
	})
	return sync.OnceFunc(func() {
		close(done)
		wg.Wait()
	})
}

func (s *shell) loop() error {
	var m msg
	for {
		ret, err := getMessage(&m, 0, 0, 0)
		if err != nil {
			return fmt.Errorf("message loop: %w", err)
		}
		if ret == 0 {
			return nil
		}
		dispatchMessage(&m)
	}
}

func wndProc(hwnd windows.HWND, message uint32, wParam, lParam uintptr) uintptr {
	s := running
	if s == nil || s.hwnd == 0 || hwnd != s.hwnd {
		return defWindowProc(hwnd, message, wParam, lParam)
	}
	switch message {
	case wmTrayCallback:
		// NOTIFYICON_VERSION_4: the event is in the low word of lParam and the
		// anchor point in wParam, as two signed words.
		switch uint32(lParam & 0xFFFF) {
		case ninSelect, ninKeySelect, wmContextMenu:
			s.openMenu(point{x: int32(int16(wParam)), y: int32(int16(wParam >> 16))})
		case wmMouseMove:
			s.refreshTip()
		}
		return 0
	case wmPollUpdate:
		s.updatePending.Store(false)
		s.session.pollUpdated()
		s.show()
		return 0
	case wmStop:
		s.cancelled = true
		s.close()
		return 0
	case wmClose:
		s.close()
		return 0
	case wmDestroy:
		s.remove()
		postQuitMessage(0)
		return 0
	case wmEndSession:
		if wParam != 0 {
			s.remove()
		}
		return 0
	case s.taskbarCreated:
		s.show()
		return 0
	}
	return defWindowProc(hwnd, message, wParam, lParam)
}

// close destroys the window, ending the message loop. Under the menu's modal
// loop it dismisses the menu instead and finishes once TrackPopupMenuEx has
// returned, since destroying the owner of an open menu is undefined.
func (s *shell) close() {
	if s.menuOpen {
		s.closeRequested = true
		_ = endMenu()
		return
	}
	if s.closing {
		return
	}
	s.closing = true
	s.stopForwarder()
	_ = destroyWindow(s.hwnd)
}

func (s *shell) openMenu(anchor point) {
	// The modal loop still dispatches messages, so a click on the icon can
	// arrive while the menu is open.
	if s.menuOpen || s.closing {
		return
	}
	if !s.anchored && getCursorPos(&anchor) != nil {
		return
	}

	menu, actions, err := buildMenu(s.session.menu(s.session.subscriptions(), time.Now()))
	if err != nil {
		return
	}
	defer func() { _ = destroyMenu(menu) }()

	// Without the foreground the menu does not close on a click elsewhere, and
	// without the WM_NULL that follows the next one may close as it opens.
	setForegroundWindow(s.hwnd)
	flags := uint32(tpmReturnCmd | tpmNoNotify | tpmRightButton | tpmLeftAlign)
	if getSystemMetrics(smMenuDropAlignment) != 0 {
		flags |= tpmRightAlign
	}
	s.menuOpen = true
	chosen := trackPopupMenuEx(menu, flags, anchor.x, anchor.y, s.hwnd, 0)
	s.menuOpen = false
	_ = postMessage(s.hwnd, wmNull, 0, 0)

	if s.closeRequested {
		s.close()
		return
	}
	if chosen <= 0 || int(chosen) > len(actions) {
		return
	}
	if s.session.perform(actions[chosen-1]) {
		s.close()
		return
	}
	s.show()
}

func (s *shell) show() {
	active := s.session.subscriptions().Active()
	now := time.Now()
	s.setIcon(s.session.presenter.IconState(active, now))

	data := s.notifyData()
	data.flags = nifMessage | nifIcon | nifTip | nifShowTip
	data.callbackMessage = wmTrayCallback
	data.icon = s.icon
	tip := s.session.presenter.Tooltip(active, now)
	copyTip(&data.tip, tip)

	// Modify first: the shell can report an add as failed after a timeout yet
	// carry it out.
	if !shellNotifyIcon(nimModify, &data) {
		if !shellNotifyIcon(nimAdd, &data) {
			return
		}
		s.versioned = false
	}
	s.shown, s.tip = active, tip
	if !s.versioned {
		data.version = notifyIconV4
		s.versioned = shellNotifyIcon(nimSetVersion, &data)
	}
}

// refreshTip brings the tooltip's ages up to date as the pointer reaches the
// icon, the one moment they are read, rather than on a timer while nobody
// looks. It recomposes what show drew rather than asking the providers again,
// since the pointer moves far more often than anything it shows changes, and
// tells the shell only when the text moved.
func (s *shell) refreshTip() {
	if s.icon == 0 {
		return
	}
	tip := s.session.presenter.Tooltip(s.shown, time.Now())
	if tip == s.tip {
		return
	}
	data := s.notifyData()
	data.flags = nifTip | nifShowTip
	copyTip(&data.tip, tip)
	if shellNotifyIcon(nimModify, &data) {
		s.tip = tip
	}
}

func (s *shell) remove() {
	data := s.notifyData()
	shellNotifyIcon(nimDelete, &data)
}

func (s *shell) notifyData() notifyIconData {
	return notifyIconData{size: uint32(unsafe.Sizeof(notifyIconData{})), hwnd: s.hwnd, id: notifyIconID}
}

// setIcon keeps the previous icon on screen when a new one cannot be created.
// The shell copies the icon it is given, so the old handle can go at once.
func (s *shell) setIcon(percent float64, level quota.Severity, stale bool) {
	bits := trayicon.Render(int(s.iconEdge), percent, level, stale)
	if len(bits) == 0 || (s.icon != 0 && bytes.Equal(bits, s.iconBits)) {
		return
	}
	icon, err := createIconFromResourceEx(&bits[0], uint32(len(bits)), true, iconResourceVer, s.iconEdge, s.iconEdge, 0)
	if err != nil {
		return
	}
	if s.icon != 0 {
		_ = destroyIcon(s.icon)
	}
	s.icon, s.iconBits = icon, bits
}

func copyTip(field *[maxTipUnitsField]uint16, text string) {
	units := utf16.Encode([]rune(truncateUTF16(text, len(field)-1)))
	n := copy(field[:len(field)-1], units)
	field[n] = 0
}

// menuBuilder records the action behind each command identifier. Identifiers
// start at 1, because TrackPopupMenuEx answers 0 for a dismissed menu.
type menuBuilder struct {
	actions []action
}

// buildMenu returns a native popup menu for items, which the caller destroys,
// and the actions its identifiers stand for.
func buildMenu(items []menuItem) (windows.Handle, []action, error) {
	var b menuBuilder
	menu, err := b.popup(items)
	return menu, b.actions, err
}

func (b *menuBuilder) popup(items []menuItem) (windows.Handle, error) {
	menu, err := createPopupMenu()
	if err != nil {
		return 0, fmt.Errorf("create popup menu: %w", err)
	}
	for position, item := range items {
		if err := b.insert(menu, uint32(position), item); err != nil {
			_ = destroyMenu(menu)
			return 0, err
		}
	}
	return menu, nil
}

func (b *menuBuilder) insert(menu windows.Handle, position uint32, item menuItem) error {
	info := menuItemInfo{size: uint32(unsafe.Sizeof(menuItemInfo{})), mask: miimFType}
	if item.kind == separator {
		info.itemType = mftSeparator
	} else {
		title, err := windows.UTF16PtrFromString(MenuRowTitle(item.row))
		if err != nil {
			return err
		}
		info.mask |= miimString | miimState
		info.typeData = title
	}

	switch item.kind {
	case readout:
		info.state = mfsDisabled
	case command, choice:
		b.actions = append(b.actions, item.action)
		info.mask |= miimID
		info.id = uint32(len(b.actions))
		if item.kind == choice {
			info.itemType = mftRadioCheck
			if item.checked {
				info.state = mfsChecked
			}
		}
	case submenu:
		sub, err := b.popup(item.children)
		if err != nil {
			return err
		}
		info.mask |= miimSubMenu
		info.subMenu = sub
	}

	if err := insertMenuItem(menu, position, true, &info); err != nil {
		// A submenu is destroyed with its parent only once it is attached.
		if info.subMenu != 0 {
			_ = destroyMenu(info.subMenu)
		}
		return fmt.Errorf("insert menu item: %w", err)
	}
	return nil
}
