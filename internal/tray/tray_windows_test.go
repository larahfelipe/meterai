package tray

import (
	"strings"
	"testing"
	"unicode/utf16"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/larahfelipe/meterai/internal/i18n"
)

var (
	testUser32           = windows.NewLazySystemDLL("user32.dll")
	procGetMenuItemCount = testUser32.NewProc("GetMenuItemCount")
	procGetMenuItemInfoW = testUser32.NewProc("GetMenuItemInfoW")
)

// A field of the wrong width shifts every field after it, and Windows then
// reads or writes past what Go allocated.
func TestStructLayoutsMatchTheSDK(t *testing.T) {
	wide := unsafe.Sizeof(uintptr(0)) == 8
	pick := func(on64, on32 uintptr) uintptr {
		if wide {
			return on64
		}
		return on32
	}
	for _, c := range []struct {
		name      string
		got, want uintptr
	}{
		{"sizeof(WNDCLASSEXW)", unsafe.Sizeof(wndClassEx{}), pick(80, 48)},
		{"sizeof(MSG)", unsafe.Sizeof(msg{}), pick(48, 28)},
		{"sizeof(NOTIFYICONDATAW)", unsafe.Sizeof(notifyIconData{}), pick(976, 956)},
		{"NOTIFYICONDATAW.szTip", unsafe.Offsetof(notifyIconData{}.tip), pick(40, 24)},
		{"NOTIFYICONDATAW.uVersion", unsafe.Offsetof(notifyIconData{}.version), pick(816, 800)},
		{"NOTIFYICONDATAW.hBalloonIcon", unsafe.Offsetof(notifyIconData{}.balloonIcon), pick(968, 952)},
		{"sizeof(MENUITEMINFOW)", unsafe.Sizeof(menuItemInfo{}), pick(80, 48)},
		{"MENUITEMINFOW.dwTypeData", unsafe.Offsetof(menuItemInfo{}.typeData), pick(56, 36)},
		{"MENUITEMINFOW.hbmpItem", unsafe.Offsetof(menuItemInfo{}.itemBmp), pick(72, 44)},
	} {
		if c.got != c.want {
			t.Errorf("%s = %d, want %d", c.name, c.got, c.want)
		}
	}
}

type nativeItem struct {
	info  menuItemInfo
	title string
}

func readNativeMenu(t *testing.T, menu windows.Handle) []nativeItem {
	t.Helper()
	count, _, err := procGetMenuItemCount.Call(uintptr(menu))
	if int32(count) < 0 {
		t.Fatalf("GetMenuItemCount: %v", err)
	}
	items := make([]nativeItem, count)
	for i := range items {
		buf := make([]uint16, 1024)
		info := menuItemInfo{
			size:     uint32(unsafe.Sizeof(menuItemInfo{})),
			mask:     miimFType | miimState | miimID | miimSubMenu | miimString,
			typeData: &buf[0],
			cch:      uint32(len(buf)),
		}
		if ok, _, err := procGetMenuItemInfoW.Call(uintptr(menu), uintptr(i), 1, uintptr(unsafe.Pointer(&info))); ok == 0 {
			t.Fatalf("GetMenuItemInfoW(%d): %v", i, err)
		}
		items[i] = nativeItem{info: info, title: windows.UTF16ToString(buf[:info.cch])}
	}
	return items
}

func TestNativeMenuMirrorsTheModel(t *testing.T) {
	for _, lang := range i18n.Available() {
		for name, subs := range menuStates() {
			model := menuFor(t, lang, subs)
			menu, actions, err := buildMenu(model)
			if err != nil {
				t.Fatalf("%s/%s: %v", lang, name, err)
			}
			seen := make(map[uint32]bool)
			compareNativeMenu(t, lang.String()+"/"+name, model, menu, actions, seen)
			if len(seen) != len(actions) {
				t.Errorf("%s/%s: %d identifiers in the menu, %d actions recorded", lang, name, len(seen), len(actions))
			}
			if err := destroyMenu(menu); err != nil {
				t.Errorf("%s/%s: DestroyMenu: %v", lang, name, err)
			}
		}
	}
}

func compareNativeMenu(t *testing.T, path string, model []menuItem, menu windows.Handle, actions []action, seen map[uint32]bool) {
	t.Helper()
	native := readNativeMenu(t, menu)
	if len(native) != len(model) {
		t.Fatalf("%s: native menu has %d entries, model %d", path, len(native), len(model))
	}
	for i, item := range model {
		got := native[i]
		where := path + " › " + item.row.Label
		if item.kind == separator {
			if got.info.itemType&mftSeparator == 0 {
				t.Errorf("%s[%d]: not drawn as a separator", path, i)
			}
			continue
		}
		if got.title != MenuRowTitle(item.row) {
			t.Errorf("%s: caption %q, want %q", where, got.title, MenuRowTitle(item.row))
		}
		disabled := got.info.state&mfsDisabled != 0
		checked := got.info.state&mfsChecked != 0
		radio := got.info.itemType&mftRadioCheck != 0
		switch item.kind {
		case readout:
			if !disabled || got.info.id != 0 {
				t.Errorf("%s: readout drawn enabled=%v id=%d", where, !disabled, got.info.id)
			}
		case command, choice:
			id := got.info.id
			if disabled || id == 0 || int(id) > len(actions) || seen[id] {
				t.Fatalf("%s: unusable identifier %d (disabled=%v, %d actions)", where, id, disabled, len(actions))
			}
			seen[id] = true
			if actions[id-1] != item.action {
				t.Errorf("%s: identifier %d stands for %+v, want %+v", where, id, actions[id-1], item.action)
			}
			if radio != (item.kind == choice) || checked != item.checked {
				t.Errorf("%s: radio=%v checked=%v, want radio=%v checked=%v", where, radio, checked, item.kind == choice, item.checked)
			}
		case submenu:
			if got.info.subMenu == 0 {
				t.Fatalf("%s: opens nothing", where)
			}
			compareNativeMenu(t, where, item.children, got.info.subMenu, actions, seen)
		}
	}
}

func TestCopyTipIsAlwaysTerminated(t *testing.T) {
	for name, text := range map[string]string{
		"empty":             "",
		"short":             "meterAI",
		"exactly the field": strings.Repeat("a", maxTipUnitsField),
		"far over":          strings.Repeat("a", 4*maxTipUnitsField),
		"surrogate at edge": strings.Repeat("a", maxTipUnitsField-2) + "😀😀",
	} {
		var field [maxTipUnitsField]uint16
		for i := range field {
			field[i] = 'x'
		}
		copyTip(&field, text)
		end := -1
		for i, u := range field {
			if u == 0 {
				end = i
				break
			}
		}
		if end < 0 {
			t.Errorf("%s: no terminator", name)
			continue
		}
		units := field[:end]
		if got := string(utf16.Decode(units)); strings.ContainsRune(got, '�') {
			t.Errorf("%s: a surrogate pair was split: %q", name, got)
		}
		if utf16Len(text) < maxTipUnitsField && string(utf16.Decode(units)) != text {
			t.Errorf("%s: text that fits was altered: %q", name, string(utf16.Decode(units)))
		}
	}
}
