package tray

import (
	"errors"
	"strings"
	"testing"
	"time"
	_ "time/tzdata" // the daylight-saving test needs a real zone on any host

	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/poll"
	"github.com/larahfelipe/meterai/internal/quota"
)

const (
	sessionLength = 5 * time.Hour
	weeklyLength  = 7 * 24 * time.Hour
)

func fiveHour(percent float64, left time.Duration) *quota.Utilization {
	return &quota.Utilization{MeterID: "anthropic:session", Name: "session", Percent: percent,
		Reset: now.Add(left), Window: sessionLength}
}

func weekly(id quota.MeterID, percent float64, left time.Duration) *quota.Utilization {
	return &quota.Utilization{MeterID: id, Name: strings.TrimPrefix(string(id), "anthropic:"), Percent: percent,
		Reset: now.Add(left), Window: weeklyLength, IsActive: id == "anthropic:weekly_all"}
}

// reading is a poll that succeeded at now.
func reading(meters ...quota.Meter) Subscription {
	return Subscription{Vendor: "anthropic", State: poll.State{
		Snapshot:  &quota.Snapshot{Vendor: "anthropic", ObservedAt: now, Meters: meters},
		UpdatedAt: now, NextPollAt: now.Add(5 * time.Minute),
	}}
}

func withOverage(sub Subscription) Subscription {
	sub.State.Snapshot.OverageAvailable = true
	return sub
}

func failing(sub Subscription) Subscription {
	sub.State.LastError = &quota.FetchError{Kind: quota.Transient, Vendor: "anthropic", Err: errors.New("timeout")}
	return sub
}

// now is a Saturday, so a reset three days ahead falls on a Tuesday.
const days = 24 * time.Hour

func TestOutlookStatesTheFactThatMattersMost(t *testing.T) {
	cases := []struct {
		name string
		sub  Subscription
		want Row
	}{
		{"normal day: the weekly budget",
			reading(fiveHour(23, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 41, 3*days)),
			Row{Label: "Weekly (7d) budget", Detail: "~20% a day until Tue"}},
		// 78% in the 2h06 since the window opened leaves 22%, which lasts ~35m.
		{"running hot: the session runs out first",
			reading(fiveHour(78, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 52, 3*days)),
			Row{Label: "Session (5h) at this pace", Detail: "runs out in ~35m"}},
		// 99.5% after six days leaves 0.5%, which lasts ~43m, before the session's 1h24.
		{"the window that runs out soonest",
			reading(fiveHour(60, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 99.5, days)),
			Row{Label: "Weekly (7d) at this pace", Detail: "runs out in ~43m"}},
		{"under a minute left",
			reading(fiveHour(99.99, 2*time.Hour+54*time.Minute)),
			Row{Label: "Session (5h) at this pace", Detail: "about to run out"}},
		{"blocked by the weekly limit",
			reading(fiveHour(12, 4*time.Hour+10*time.Minute), weekly("anthropic:weekly_all", 100, 3*days)),
			Row{Label: "Weekly (7d) limit reached", Detail: "until Tue 6:00 PM"}},
		{"a full window within a day",
			reading(fiveHour(100, 3*time.Hour+10*time.Minute), weekly("anthropic:weekly_all", 52, 3*days)),
			Row{Label: "Session (5h) limit reached", Detail: "back in 3h10"}},
		{"full, but credits carry on",
			withOverage(reading(fiveHour(12, 4*time.Hour), weekly("anthropic:weekly_all", 100, 3*days))),
			Row{Label: "Weekly (7d) limit reached", Detail: "using credits"}},
		{"full, reset unknown",
			reading(&quota.Utilization{MeterID: "anthropic:weekly_all", Name: "weekly_all", Percent: 100}),
			Row{Label: "Weekly (7d) limit reached"}},
		{"two full windows: the one that frees up last",
			reading(fiveHour(100, 3*time.Hour), weekly("anthropic:weekly_all", 100, 3*days)),
			Row{Label: "Weekly (7d) limit reached", Detail: "until Tue 6:00 PM"}},
		{"a full window with no reset frees up last of all",
			reading(weekly("anthropic:weekly_all", 100, 3*days),
				&quota.Utilization{MeterID: "anthropic:weekly_opus", Name: "weekly_opus", Percent: 104}),
			Row{Label: "Weekly Opus (7d) limit reached"}},
		{"the fullest multi-day window sets the budget",
			reading(weekly("anthropic:weekly_all", 41, 3*days), weekly("anthropic:weekly_opus", 55, 3*days)),
			Row{Label: "Weekly Opus (7d) budget", Detail: "~15% a day until Tue"}},
		// Seven calendar days ahead, the weekday would also be today's.
		{"a budget a week out counts days",
			reading(weekly("anthropic:weekly_all", 10, 6*days+23*time.Hour)),
			Row{Label: "Weekly (7d) budget", Detail: "~13% a day for 7 days"}},
		{"nothing worth stating",
			reading(fiveHour(23, 2*time.Hour+54*time.Minute)), Row{}},
		{"no budget for less than a day",
			reading(weekly("anthropic:weekly_all", 41, 23*time.Hour)), Row{}},
		{"no budget for a window of unknown length",
			reading(&quota.Utilization{MeterID: "anthropic:weekly_all", Percent: 41, Reset: now.Add(3 * days)}), Row{}},
		{"no budget for a reset beyond the window",
			reading(weekly("anthropic:weekly_all", 41, weeklyLength+time.Hour)), Row{}},
		{"before the first poll", Subscription{Vendor: "anthropic"}, Row{}},
	}
	presenter := presenterFor(t, i18n.LangEnUS)
	for _, tc := range cases {
		if got := presenter.OutlookRow(tc.sub, now); got != tc.want {
			t.Errorf("%s: OutlookRow = %+v, want %+v", tc.name, got, tc.want)
		}
	}
}

func TestOutlookRendersInPortuguese(t *testing.T) {
	presenter := presenterFor(t, i18n.LangPtBR)
	cases := map[string]struct {
		sub  Subscription
		want Row
	}{
		"budget": {reading(weekly("anthropic:weekly_all", 41, 3*days)),
			Row{Label: "Orçamento Semanal (7d)", Detail: "~20% por dia até ter"}},
		"budget in days": {reading(weekly("anthropic:weekly_all", 10, 6*days+23*time.Hour)),
			Row{Label: "Orçamento Semanal (7d)", Detail: "~13% por dia durante 7 dias"}},
		"pace": {reading(fiveHour(78, 2*time.Hour+54*time.Minute)),
			Row{Label: "Sessão (5h) neste ritmo", Detail: "acaba em ~35min"}},
		"limit": {reading(weekly("anthropic:weekly_all", 100, 3*days)),
			Row{Label: "Semanal (7d) no limite", Detail: "até ter 18:00"}},
		"limit within a day": {reading(fiveHour(100, 3*time.Hour+10*time.Minute)),
			Row{Label: "Sessão (5h) no limite", Detail: "volta em 3h10"}},
		"credits": {withOverage(reading(weekly("anthropic:weekly_all", 100, 3*days))),
			Row{Label: "Semanal (7d) no limite", Detail: "usando créditos"}},
	}
	for name, tc := range cases {
		if got := presenter.OutlookRow(tc.sub, now); got != tc.want {
			t.Errorf("%s: OutlookRow = %+v, want %+v", name, got, tc.want)
		}
	}
}

// Once polling fails, a projection or a budget would be read off an old figure.
// A full window is still full until it resets, so that fact survives.
func TestOutlookOnAFailedPollKeepsOnlyAFullWindow(t *testing.T) {
	presenter := presenterFor(t, i18n.LangEnUS)
	for name, sub := range map[string]Subscription{
		"pace":   reading(fiveHour(78, 2*time.Hour+54*time.Minute)),
		"budget": reading(weekly("anthropic:weekly_all", 41, 3*days)),
	} {
		if got := presenter.OutlookRow(failing(sub), now); got != (Row{}) {
			t.Errorf("%s: OutlookRow on a failed poll = %+v, want none", name, got)
		}
	}
	full := failing(reading(weekly("anthropic:weekly_all", 100, 3*days)))
	if got := presenter.OutlookRow(full, now); got.Label != "Weekly (7d) limit reached" {
		t.Errorf("OutlookRow on a failed poll = %+v, want the full window kept", got)
	}
}

// lapsedReading is the defect this guards against: polls failing past a reset,
// with the last reading taken 47 minutes ago and the session reset 12 ago.
func lapsedReading() Subscription {
	sub := failing(reading(
		&quota.Utilization{MeterID: "anthropic:session", Name: "session", Percent: 100,
			Reset: now.Add(-12 * time.Minute), Window: sessionLength, IsActive: true},
		weekly("anthropic:weekly_all", 74, 3*days),
	))
	sub.State.Snapshot.ObservedAt = now.Add(-47 * time.Minute)
	sub.State.UpdatedAt = now.Add(-47 * time.Minute)
	sub.State.Snapshot.Meters[1].(*quota.Utilization).IsActive = false
	return sub
}

func TestAWindowThatResetSinceTheReadingShowsNoFigure(t *testing.T) {
	rows := presenterFor(t, i18n.LangEnUS).MeterRows(lapsedReading(), now)
	want := Row{Label: "Session (5h) · reset 12m ago", Detail: noReading}
	if rows[0] != want {
		t.Errorf("lapsed row = %+v, want %+v", rows[0], want)
	}
	if rows[1].Detail != "74%" || rows[1].Gauge == nil {
		t.Errorf("current row = %+v, want its figure and gauge untouched", rows[1])
	}
	if got := MenuRowTitle(rows[0]); got != "Session (5h) · reset 12m ago\t—" {
		t.Errorf("caption = %q", got)
	}

	pt := presenterFor(t, i18n.LangPtBR).MeterRows(lapsedReading(), now)
	if pt[0].Label != "Sessão (5h) · reset há 12min" {
		t.Errorf("pt-BR lapsed label = %q", pt[0].Label)
	}
}

func TestAWindowThatResetSinceTheReadingIsOutOfTheOutlook(t *testing.T) {
	// The session was full when read; it reset since, so it blocks nothing now.
	if got := presenterFor(t, i18n.LangEnUS).OutlookRow(lapsedReading(), now); got != (Row{}) {
		t.Errorf("OutlookRow = %+v, want none: the only full window has reset", got)
	}
}

func TestAWindowThatResetSinceTheReadingIsOutOfTheTooltip(t *testing.T) {
	tip := presenterFor(t, i18n.LangEnUS).Tooltip(lapsedReading(), now)
	if !strings.HasPrefix(tip, "Session (5h)  —\nWeekly (7d)  74%\n") {
		t.Errorf("tooltip = %q", tip)
	}
}

func TestAWindowThatResetSinceTheReadingNeitherFillsNorColoursTheIcon(t *testing.T) {
	percent, level, stale := presenterFor(t, i18n.LangEnUS).IconState(lapsedReading(), now)
	if percent != 74 || level != quota.SeverityNormal || !stale {
		t.Errorf("IconState = %v, %v, %v; want the current weekly figure, greyed", percent, level, stale)
	}

	allLapsed := lapsedReading()
	allLapsed.State.Snapshot.Meters = allLapsed.State.Snapshot.Meters[:1]
	percent, _, stale = presenterFor(t, i18n.LangEnUS).IconState(allLapsed, now)
	if percent != 0 || !stale {
		t.Errorf("IconState with every window reset = %v, stale %v; want empty and greyed", percent, stale)
	}
}

func TestTooltipLeadsWithTheOutlook(t *testing.T) {
	sub := reading(fiveHour(78, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 52, 3*days))
	tip := presenterFor(t, i18n.LangEnUS).Tooltip(sub, now)
	want := "Session (5h) at this pace  runs out in ~35m\nSession (5h)  78%\nWeekly (7d)  52%\nUpdated moments ago"
	if tip != want {
		t.Errorf("tooltip = %q, want %q", tip, want)
	}

	full := reading(&quota.Utilization{MeterID: "anthropic:weekly_all", Name: "weekly_all", Percent: 100})
	if tip := presenterFor(t, i18n.LangEnUS).Tooltip(full, now); !strings.HasPrefix(tip, "Weekly (7d) limit reached\n") {
		t.Errorf("an outlook with no detail carries no trailing gap: %q", tip)
	}
}

func TestOutlookFollowsTheMetersOnEveryProviderEntry(t *testing.T) {
	hot := reading(fiveHour(78, 2*time.Hour+54*time.Minute))
	menu := menuFor(t, i18n.LangEnUS, Subscriptions{hot})
	labels := func(items []menuItem) []string {
		var out []string
		for _, item := range items {
			out = append(out, item.row.Label)
		}
		return out
	}

	first := strings.Join(labels(menu), "|")
	if !strings.Contains(first, "Session (5h) · resets in 2h54|Session (5h) at this pace||") {
		t.Errorf("first level = %q, want the outlook closing the reading group", first)
	}
	var entry []menuItem
	for _, item := range menu {
		if item.kind == submenu && item.row.Label == "Providers" {
			entry = item.children[0].children
		}
	}
	if got := strings.Join(labels(entry), "|"); !strings.HasSuffix(got, "Session (5h) at this pace|Updated moments ago · next in 5m") {
		t.Errorf("provider entry = %q, want the outlook between the meters and the status", got)
	}
}

func TestResetIsStatedAsADayAndTimeOnlyWhereAWeekdayIsUnambiguous(t *testing.T) {
	presenter := presenterFor(t, i18n.LangEnUS)
	label := func(at, from time.Time) string {
		sub := reading(&quota.Utilization{MeterID: "anthropic:weekly_all", Name: "weekly_all", Percent: 5, Reset: at})
		sub.State.Snapshot.ObservedAt = from
		return presenter.MeterRows(sub, from)[0].Label
	}
	cases := map[string]struct {
		left time.Duration
		want string
	}{
		"just under a day":              {days - time.Minute, "Weekly (7d) · resets in 23h59"},
		"a day":                         {days, "Weekly (7d) · resets Sun 6:00 PM"},
		"six calendar days":             {6 * days, "Weekly (7d) · resets Fri 6:00 PM"},
		"six calendar days, over 6×24h": {6*days + 5*time.Hour, "Weekly (7d) · resets Fri 11:00 PM"},
		"seven calendar days, under 7d": {6*days + 7*time.Hour, "Weekly (7d) · resets in 6d07h"},
	}
	for name, tc := range cases {
		if got := label(now.Add(tc.left), now); got != tc.want {
			t.Errorf("%s: label = %q, want %q", name, got, tc.want)
		}
	}

	// The clock is read in the caller's location, not in the vendor's UTC.
	brasilia := time.FixedZone("UTC-3", -3*60*60)
	if got := label(now.Add(3*days), now.In(brasilia)); got != "Weekly (7d) · resets Tue 3:00 PM" {
		t.Errorf("in UTC-3: label = %q", got)
	}

	// Clocks spring forward on 2026-03-08 in New York: six days and twenty
	// minutes after Monday 23:30 is the following Monday 00:50, today's weekday,
	// which counting in 24-hour steps would take for six days ahead.
	newYork, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatalf("load zone: %v", err)
	}
	monday := time.Date(2026, 3, 2, 23, 30, 0, 0, newYork)
	if got := label(monday.Add(6*days+20*time.Minute), monday); got != "Weekly (7d) · resets in 6d00h" {
		t.Errorf("across a daylight-saving change: label = %q, want a countdown", got)
	}
}
