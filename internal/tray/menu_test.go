package tray

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/poll"
	"github.com/larahfelipe/meterai/internal/quota"
)

func menuFor(t *testing.T, lang i18n.Lang, subs Subscriptions) []menuItem {
	t.Helper()
	presenter := presenterFor(t, lang)
	return presenter.buildMenu(subs, presenter.StatusText(subs.Active(), now), now)
}

func menuStates() map[string]Subscriptions {
	failing := Subscription{Vendor: "openai", State: poll.State{LastError: &quota.FetchError{
		Kind: quota.Unauthorized, Vendor: "openai", RenewHint: "codex login", Err: errors.New("expired"),
	}}}
	return map[string]Subscriptions{
		"nothing wired":            {},
		"before the first poll":    {{Vendor: "anthropic"}},
		"live":                     {live()},
		"live without documents":   {{Vendor: "anthropic", State: liveState()}},
		"vendor with no account":   {{Vendor: "openai", State: liveState()}},
		"two providers, one fails": {live(), failing},
		"second provider fails":    {failing, live()},
	}
}

func walkMenu(items []menuItem, path string, visit func(path string, level []menuItem)) {
	visit(path, items)
	for _, item := range items {
		if item.kind == submenu {
			walkMenu(item.children, path+" › "+item.row.Label, visit)
		}
	}
}

func TestNoSeparatorBoundsNothing(t *testing.T) {
	for _, lang := range i18n.Available() {
		for name, subs := range menuStates() {
			walkMenu(menuFor(t, lang, subs), "", func(path string, level []menuItem) {
				for i, item := range level {
					if item.kind != separator {
						continue
					}
					if i == 0 || i == len(level)-1 || level[i-1].kind == separator {
						t.Errorf("%s/%s: menu%s has a separator bounding nothing at %d", lang, name, path, i)
					}
				}
			})
		}
	}
}

func TestEveryEntrySaysSomething(t *testing.T) {
	for _, lang := range i18n.Available() {
		for name, subs := range menuStates() {
			walkMenu(menuFor(t, lang, subs), "", func(path string, level []menuItem) {
				if len(level) == 0 {
					t.Errorf("%s/%s: submenu%s opens onto nothing", lang, name, path)
				}
				for _, item := range level {
					if item.kind == separator {
						continue
					}
					if MenuRowTitle(item.row) == "" {
						t.Errorf("%s/%s: menu%s has a blank %v entry", lang, name, path, item.kind)
					}
				}
			})
		}
	}
}

func TestFirstLevelReadsInFourGroups(t *testing.T) {
	menu := menuFor(t, i18n.LangEnUS, Subscriptions{live()})
	var groups [][]string
	current := []string{}
	for _, item := range menu {
		if item.kind == separator {
			groups = append(groups, current)
			current = []string{}
			continue
		}
		current = append(current, item.row.Label)
	}
	groups = append(groups, current)

	want := [][]string{
		{AppName},
		{"Anthropic", "Opus • High Effort", "Session (5h) · resets in 2h54", "Weekly (7d) · resets Sun 7:44 PM"},
		{"Updated 1m ago · next in 3m", "Refresh now"},
		{"Providers", "Settings", "Quit"},
	}
	if len(groups) != len(want) {
		t.Fatalf("first level has %d groups, want %d: %q", len(groups), len(want), groups)
	}
	for i := range want {
		if !slices.Equal(groups[i], want[i]) {
			t.Errorf("group %d = %q, want %q", i, groups[i], want[i])
		}
	}
}

func TestMenuWithNothingWiredStillOpens(t *testing.T) {
	menu := menuFor(t, i18n.LangEnUS, Subscriptions{})
	var labels []string
	for _, item := range menu {
		labels = append(labels, item.row.Label)
	}
	if got := strings.Join(labels, "|"); got != AppName+"||Polling…|Refresh now||Settings|Quit" {
		t.Errorf("first level = %q", got)
	}
}

func TestOnlyCommandsAndChoicesCarryAnAction(t *testing.T) {
	walkMenu(menuFor(t, i18n.LangEnUS, Subscriptions{live()}), "", func(path string, level []menuItem) {
		for _, item := range level {
			hasAction := item.action != (action{})
			if acts := item.kind == command || item.kind == choice; acts != hasAction {
				t.Errorf("menu%s: %v entry %q has action %+v", path, item.kind, item.row.Label, item.action)
			}
		}
	})
}

func TestProviderSubmenuSeparatesOnlyAnAccountThatExists(t *testing.T) {
	presenter := presenterFor(t, i18n.LangEnUS)

	withAccount := presenter.providerList(Subscriptions{live()}, now)[0].children
	separatorAt := slices.IndexFunc(withAccount, func(item menuItem) bool { return item.kind == separator })
	if separatorAt < 0 {
		t.Fatalf("submenu %+v does not set the account apart", withAccount)
	}
	if got := withAccount[separatorAt-1].row.Label; !strings.HasPrefix(got, "Updated") {
		t.Errorf("the account group follows %q, want the status line", got)
	}
	for _, item := range withAccount[separatorAt+1:] {
		if item.kind != readout {
			t.Errorf("account group carries a %v entry %q", item.kind, item.row.Label)
		}
	}

	without := presenter.providerList(Subscriptions{{Vendor: "openai", State: liveState()}}, now)[0].children
	if slices.ContainsFunc(without, func(item menuItem) bool { return item.kind == separator }) {
		t.Errorf("submenu %+v carries a separator with no account under it", without)
	}
}

// Without its status line a failing provider looks like one never asked.
func TestEveryProviderEntryStatesItsOwnStatus(t *testing.T) {
	subs := menuStates()["two providers, one fails"]
	entries := presenterFor(t, i18n.LangEnUS).providerList(subs, now)
	if len(entries) != 2 {
		t.Fatalf("provider list has %d entries, want 2", len(entries))
	}
	if !slices.ContainsFunc(entries[1].children, func(item menuItem) bool {
		return strings.Contains(item.row.Label, "codex login")
	}) {
		t.Errorf("the failing provider's submenu does not say why: %+v", entries[1].children)
	}
}

func TestMeterRowsAreBoundedInTheVendorsOrder(t *testing.T) {
	meters := make([]quota.Meter, 0, maxMeterRows+4)
	for i := range maxMeterRows + 4 {
		meters = append(meters, &quota.Utilization{
			MeterID: quota.MeterID(fmt.Sprintf("anthropic:window_%02d", i)), Name: fmt.Sprintf("window_%02d", i),
			Percent: float64(i), Reset: now.Add(time.Duration(i+1) * time.Hour),
		})
	}
	sub := metering(poll.State{Snapshot: &quota.Snapshot{Vendor: "anthropic", Plan: "pro", Meters: meters}})

	meterLabels := func(items []menuItem) []string {
		var labels []string
		for _, item := range items {
			if item.row.Gauge != nil {
				labels = append(labels, strings.Fields(item.row.Label)[0])
			}
		}
		return labels
	}
	want := make([]string, 0, maxMeterRows)
	for i := range maxMeterRows {
		want = append(want, fmt.Sprintf("window_%02d", i))
	}

	menu := menuFor(t, i18n.LangEnUS, Subscriptions{sub})
	if got := meterLabels(menu); !slices.Equal(got, want) {
		t.Errorf("first level meters = %q, want %q", got, want)
	}
	entry := presenterFor(t, i18n.LangEnUS).providerList(Subscriptions{sub}, now)[0]
	if got := meterLabels(entry.children); !slices.Equal(got, want) {
		t.Errorf("provider submenu meters = %q, want %q", got, want)
	}
}

func TestSettingsChoicesTickTheValueInForce(t *testing.T) {
	presenter := NewPresenter(configWith(t, 60, 85))
	settings := presenter.settingsMenu()

	ticked := map[actionKind][]action{}
	offered := map[actionKind]int{}
	walkMenu(settings.children, "", func(_ string, level []menuItem) {
		for _, item := range level {
			if item.kind != choice {
				continue
			}
			offered[item.action.kind]++
			if item.checked {
				ticked[item.action.kind] = append(ticked[item.action.kind], item.action)
			}
		}
	})

	cfg := presenter.Config()
	for kind, want := range map[actionKind]action{
		setWarnAction:     {kind: setWarnAction, percent: 60},
		setCriticalAction: {kind: setCriticalAction, percent: 85},
		setIntervalAction: {kind: setIntervalAction, interval: time.Duration(cfg.PollInterval)},
		setLanguageAction: {kind: setLanguageAction, lang: i18n.LangEnUS},
	} {
		if offered[kind] < 2 {
			t.Errorf("%v: %d choices offered, want a list", kind, offered[kind])
		}
		if got := ticked[kind]; len(got) != 1 || got[0] != want {
			t.Errorf("%v: ticked %+v, want exactly %+v", kind, got, want)
		}
	}
}

func TestLanguageChoicesNameThemselves(t *testing.T) {
	for _, lang := range i18n.Available() {
		settings := presenterFor(t, lang).settingsMenu()
		var names []string
		walkMenu(settings.children, "", func(_ string, level []menuItem) {
			for _, item := range level {
				if item.action.kind == setLanguageAction {
					names = append(names, item.row.Label)
				}
			}
		})
		want := make([]string, 0, len(i18n.Available()))
		for _, available := range i18n.Available() {
			want = append(want, available.NativeName())
		}
		if !slices.Equal(names, want) {
			t.Errorf("%s: languages offered as %q, want %q", lang, names, want)
		}
	}
}

func TestMeterGaugeLevelAgreesWithTheIcon(t *testing.T) {
	for _, percent := range []float64{0, 59.9, 60, 84.9, 85, 100, 140} {
		presenter := NewPresenter(configWith(t, 60, 85))
		sub := metering(poll.State{Snapshot: &quota.Snapshot{Vendor: "anthropic", Meters: []quota.Meter{
			&quota.Utilization{MeterID: "anthropic:session", Name: "session", Percent: percent, Level: quota.SeverityNormal},
		}}})
		_, iconLevel, _ := presenter.IconState(sub, now)
		gauge := presenter.MeterRows(sub, now)[0].Gauge
		if gauge == nil || gauge.Level != iconLevel || gauge.Percent != percent {
			t.Errorf("%v%%: gauge = %+v, icon level %v", percent, gauge, iconLevel)
		}
	}
}

func TestMeterGaugeKeepsTheVendorsEscalation(t *testing.T) {
	sub := metering(poll.State{Snapshot: &quota.Snapshot{Vendor: "anthropic", Meters: []quota.Meter{
		&quota.Utilization{MeterID: "anthropic:session", Name: "session", Percent: 5, Level: quota.SeverityCritical},
	}}})
	gauge := presenterFor(t, i18n.LangEnUS).MeterRows(sub, now)[0].Gauge
	if gauge == nil || gauge.Level != quota.SeverityCritical {
		t.Errorf("gauge = %+v, want the vendor's critical level kept", gauge)
	}
}

// §3.8: an account field on the first level is read by anyone sharing the screen.
func TestNoAccountDetailReachesTheFirstLevel(t *testing.T) {
	sub := live()
	walkMenu(menuFor(t, i18n.LangEnUS, Subscriptions{sub}), "", func(path string, level []menuItem) {
		if strings.HasPrefix(path, " › Providers › ") {
			return
		}
		for _, item := range level {
			title := MenuRowTitle(item.row)
			for _, field := range []string{sub.Account.Email, sub.Account.Organization} {
				if strings.Contains(title, field) {
					t.Errorf("menu%s row %q carries the account field %q", path, title, field)
				}
			}
		}
	})
}
