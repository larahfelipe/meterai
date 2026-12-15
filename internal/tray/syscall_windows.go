package tray

import "golang.org/x/sys/windows"

// mkwinsyscall resolves every procedure from the system directory, never
// through the DLL search path.
//
//sys	registerClassEx(class *wndClassEx) (atom uint16, err error) = user32.RegisterClassExW
//sys	unregisterClass(className *uint16, instance windows.Handle) (err error) = user32.UnregisterClassW
//sys	createWindowEx(exStyle uint32, className *uint16, windowName *uint16, style uint32, x int32, y int32, width int32, height int32, parent windows.HWND, menu windows.Handle, instance windows.Handle, param uintptr) (hwnd windows.HWND, err error) = user32.CreateWindowExW
//sys	destroyWindow(hwnd windows.HWND) (err error) = user32.DestroyWindow
//sys	defWindowProc(hwnd windows.HWND, message uint32, wParam uintptr, lParam uintptr) (result uintptr) = user32.DefWindowProcW
//sys	getMessage(m *msg, hwnd windows.HWND, filterMin uint32, filterMax uint32) (ret int32, err error) [failretval==-1] = user32.GetMessageW
//sys	dispatchMessage(m *msg) (result uintptr) = user32.DispatchMessageW
//sys	postMessage(hwnd windows.HWND, message uint32, wParam uintptr, lParam uintptr) (err error) = user32.PostMessageW
//sys	postQuitMessage(exitCode int32) = user32.PostQuitMessage
//sys	registerWindowMessage(name *uint16) (message uint32, err error) = user32.RegisterWindowMessageW
//sys	createPopupMenu() (menu windows.Handle, err error) = user32.CreatePopupMenu
//sys	destroyMenu(menu windows.Handle) (err error) = user32.DestroyMenu
//sys	insertMenuItem(menu windows.Handle, item uint32, byPosition bool, info *menuItemInfo) (err error) = user32.InsertMenuItemW
//sys	trackPopupMenuEx(menu windows.Handle, flags uint32, x int32, y int32, hwnd windows.HWND, params uintptr) (cmd int32) = user32.TrackPopupMenuEx
//sys	setForegroundWindow(hwnd windows.HWND) (ok bool) = user32.SetForegroundWindow
//sys	getCursorPos(pt *point) (err error) = user32.GetCursorPos
//sys	endMenu() (err error) = user32.EndMenu
//sys	getSystemMetrics(index int32) (value int32) = user32.GetSystemMetrics
//sys	createIconFromResourceEx(bits *byte, size uint32, isIcon bool, version uint32, width int32, height int32, flags uint32) (icon windows.Handle, err error) = user32.CreateIconFromResourceEx
//sys	destroyIcon(icon windows.Handle) (err error) = user32.DestroyIcon
//sys	setProcessDpiAwarenessContext(context uintptr) (err error) = user32.SetProcessDpiAwarenessContext?
//sys	shellNotifyIcon(message uint32, data *notifyIconData) (ok bool) = shell32.Shell_NotifyIconW

const (
	wmNull              = 0x0000
	wmDestroy           = 0x0002
	wmClose             = 0x0010
	wmEndSession        = 0x0016
	wmContextMenu       = 0x007B
	wmMouseMove         = 0x0200
	wmUser              = 0x0400
	wmApp               = 0x8000
	wsOverlapped        = 0x00000000
	smMenuDropAlignment = 40 // SM_MENUDROPALIGNMENT
	smCxSmIcon          = 49 // SM_CXSMICON
)

const (
	nimAdd           = 0x0
	nimModify        = 0x1
	nimDelete        = 0x2
	nimSetVersion    = 0x4
	nifMessage       = 0x01
	nifIcon          = 0x02
	nifTip           = 0x04
	nifShowTip       = 0x80
	notifyIconV4     = 4
	ninSelect        = wmUser + 0
	ninKeySelect     = ninSelect | 0x1 // NINF_KEY
	maxTipUnitsField = 128             // NOTIFYICONDATAW.szTip, terminator included
)

const (
	miimState       = 0x0001
	miimID          = 0x0002
	miimSubMenu     = 0x0004
	miimString      = 0x0040
	miimFType       = 0x0100
	mftSeparator    = 0x0800
	mftRadioCheck   = 0x0200
	mfsDisabled     = 0x0003
	mfsChecked      = 0x0008
	tpmLeftAlign    = 0x0000
	tpmRightButton  = 0x0002
	tpmRightAlign   = 0x0008
	tpmNoNotify     = 0x0080
	tpmReturnCmd    = 0x0100
	iconResourceVer = 0x00030000 // the only version CreateIconFromResourceEx accepts
)

// dpiAwarenessContextPerMonitorV2 is DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2,
// a pseudo-handle the SDK defines as ((DPI_AWARENESS_CONTEXT)-4).
const dpiAwarenessContextPerMonitorV2 = ^uintptr(3)

type wndClassEx struct {
	size       uint32
	style      uint32
	wndProc    uintptr
	clsExtra   int32
	wndExtra   int32
	instance   windows.Handle
	icon       windows.Handle
	cursor     windows.Handle
	background windows.Handle
	menuName   *uint16
	className  *uint16
	iconSmall  windows.Handle
}

type point struct {
	x, y int32
}

type msg struct {
	hwnd    windows.HWND
	message uint32
	wParam  uintptr
	lParam  uintptr
	time    uint32
	pt      point
}

// notifyIconData is the full Vista-and-later NOTIFYICONDATAW, the layout that
// carries the 128-unit tooltip and the version field.
type notifyIconData struct {
	size            uint32
	hwnd            windows.HWND
	id              uint32
	flags           uint32
	callbackMessage uint32
	icon            windows.Handle
	tip             [maxTipUnitsField]uint16
	state           uint32
	stateMask       uint32
	info            [256]uint16
	version         uint32 // a union with uTimeout, which this app never sets
	infoTitle       [64]uint16
	infoFlags       uint32
	guidItem        windows.GUID
	balloonIcon     windows.Handle
}

type menuItemInfo struct {
	size         uint32
	mask         uint32
	itemType     uint32
	state        uint32
	id           uint32
	subMenu      windows.Handle
	checkedBmp   windows.Handle
	uncheckedBmp windows.Handle
	itemData     uintptr
	typeData     *uint16
	cch          uint32
	itemBmp      windows.Handle
}
