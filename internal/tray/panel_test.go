package tray

import (
	"math"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/larahfelipe/meterai/internal/config"
	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/quota"
)

func panelKinds(lines []panelLine) []panelKind {
	kinds := make([]panelKind, 0, len(lines))
	for _, line := range lines {
		kinds = append(kinds, line.kind)
	}
	return kinds
}

func TestPanelGivesEveryProviderACard(t *testing.T) {
	anthropic := reading(fiveHour(78, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 52, 3*days))
	openai := reading(&quota.Utilization{MeterID: "openai:session", Name: "session", Percent: 12})
	openai.Vendor = "openai"
	openai.State.Snapshot.Vendor = "openai"

	got := presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{anthropic, openai}, "", now)
	want := []panelKind{
		panelHeader,
		panelDivider, panelTitle, panelMeter, panelMeter, panelOutlook, panelCaption,
		panelDivider, panelTitle, panelMeter, panelCaption,
	}
	if kinds := panelKinds(got.lines); !slices.Equal(kinds, want) {
		t.Fatalf("kinds = %v, want %v", kinds, want)
	}
	if got.lines[0].row != presenterFor(t, i18n.LangEnUS).HeaderRow() {
		t.Errorf("header = %+v", got.lines[0].row)
	}
	if got.lines[5].row.Label != "Session (5h) at this pace" {
		t.Errorf("outlook = %+v", got.lines[5].row)
	}
	if got.lines[6].row.Label != "Updated moments ago · next in 5m" {
		t.Errorf("status = %+v", got.lines[6].row)
	}
	if got.refresh != "Refresh now" || got.options != "Options" {
		t.Errorf("buttons = %q, %q", got.refresh, got.options)
	}
}

func TestPanelRendersInPortuguese(t *testing.T) {
	got := presenterFor(t, i18n.LangPtBR).buildPanel(Subscriptions{live()}, "", now)
	if got.refresh != "Atualizar agora" || got.options != "Opções" {
		t.Errorf("buttons = %q, %q", got.refresh, got.options)
	}
}

// The panel is what anyone glancing at the screen sees, as the first level of
// the menu is, so the account fields stay behind each provider's menu entry.
func TestPanelCarriesNoAccountField(t *testing.T) {
	sub := live()
	presenter := presenterFor(t, i18n.LangEnUS)
	fields := presenter.AccountRows(sub)
	if len(fields) == 0 {
		t.Fatal("the fixture has no account rows to look for")
	}
	for _, line := range presenter.buildPanel(Subscriptions{sub}, "", now).lines {
		for _, field := range fields {
			if field.Detail != "" && (strings.Contains(line.row.Label, field.Detail) || strings.Contains(line.row.Detail, field.Detail)) {
				t.Errorf("panel line %+v carries account field %q", line.row, field.Detail)
			}
		}
	}
}

func TestPanelWithNothingWiredStillOpens(t *testing.T) {
	got := presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{}, "", now)
	if kinds := panelKinds(got.lines); !slices.Equal(kinds, []panelKind{panelHeader}) {
		t.Errorf("kinds = %v, want the header alone", kinds)
	}
}

func TestPanelEndsOnANotice(t *testing.T) {
	got := presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{live()}, "Polled too recently — wait a moment", now)
	last := got.lines[len(got.lines)-2:]
	if last[0].kind != panelDivider || last[1].kind != panelCaption || last[1].row.Label != "Polled too recently — wait a moment" {
		t.Errorf("panel ends with %+v", last)
	}
}

func TestPanelBoundsMetersLikeTheMenu(t *testing.T) {
	meters := make([]quota.Meter, maxMeterRows+2)
	for i := range meters {
		meters[i] = &quota.Utilization{MeterID: "anthropic:session", Name: "session", Percent: 10}
	}
	lines := presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{reading(meters...)}, "", now).lines
	count := 0
	for _, line := range lines {
		if line.kind == panelMeter {
			count++
		}
	}
	if count != maxMeterRows {
		t.Errorf("meter lines = %d, want %d", count, maxMeterRows)
	}
}

func panelMeters(lines []panelLine) []panelLine {
	var meters []panelLine
	for _, line := range lines {
		if line.kind == panelMeter {
			meters = append(meters, line)
		}
	}
	return meters
}

func TestPanelBarsCarryFillPaceAndTone(t *testing.T) {
	sub := reading(
		fiveHour(78, 2*time.Hour+54*time.Minute),
		weekly("anthropic:weekly_all", 92, 3*days),
		&quota.Utilization{MeterID: "anthropic:weekly_opus", Name: "weekly_opus", Percent: 30},
	)
	meters := panelMeters(presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{sub}, "", now).lines)

	// 2h06 of the session's 5h are gone: an even pace would stand at 42%.
	want := []panelBar{
		{fill: 0.78, pace: 0.42, tone: toneWarning},
		{fill: 0.92, pace: 4.0 / 7, tone: toneCritical},
		{fill: 0.30, pace: -1, tone: toneNormal},
	}
	for i, line := range meters {
		bar := line.bar
		if bar == nil || math.Abs(bar.fill-want[i].fill) > 1e-9 || math.Abs(bar.pace-want[i].pace) > 1e-9 || bar.tone != want[i].tone {
			t.Errorf("meter %d (%s): bar = %+v, want %+v", i, line.row.Label, bar, want[i])
		}
	}
	if meters[0].row.Detail != "78%" || meters[0].row.Gauge != nil {
		t.Errorf("meter row = %+v, want the figure and no textual gauge", meters[0].row)
	}
}

// The pace mark is placed at the moment of the reading, as the fill is, so
// time passing since does not move one against the other.
func TestPanelPaceIsPlacedAtTheReading(t *testing.T) {
	sub := reading(fiveHour(50, 2*time.Hour+30*time.Minute))
	later := now.Add(time.Hour)
	bar := panelMeters(presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{sub}, "", later).lines)[0].bar
	if math.Abs(bar.pace-0.5) > 1e-9 {
		t.Errorf("pace = %v, want 0.5 as of the reading", bar.pace)
	}
}

func TestPanelMutesAReadingNoLongerConfirmed(t *testing.T) {
	sub := failing(reading(weekly("anthropic:weekly_all", 95, 3*days)))
	bar := panelMeters(presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{sub}, "", now).lines)[0].bar
	if bar == nil || bar.tone != toneMuted || bar.fill != 0.95 {
		t.Errorf("bar = %+v, want the figure muted", bar)
	}
}

func TestPanelDrawsNoBarForAWindowThatReset(t *testing.T) {
	meters := panelMeters(presenterFor(t, i18n.LangEnUS).buildPanel(Subscriptions{lapsedReading()}, "", now).lines)
	if meters[0].bar != nil || meters[0].row.Detail != noReading {
		t.Errorf("lapsed meter = %+v, bar %+v; want no figure and no bar", meters[0].row, meters[0].bar)
	}
	if meters[1].bar == nil {
		t.Error("the current window lost its bar")
	}
}

func TestBarFillClampsForDisplayOnly(t *testing.T) {
	cases := map[float64]float64{
		math.NaN():                  0,
		-5:                          0,
		0:                           0,
		0.1:                         minBarFill,
		minBarFill * 100:            minBarFill,
		50:                          0.5,
		99.9:                        0.999,
		100:                         1,
		130:                         1,
		math.Inf(1):                 1,
		math.SmallestNonzeroFloat64: minBarFill,
	}
	for percent, want := range cases {
		if got := barFill(percent); math.Abs(got-want) > 1e-12 {
			t.Errorf("barFill(%v) = %v, want %v", percent, got, want)
		}
	}
}

func TestPanelOptionsAreTheMenuNavigation(t *testing.T) {
	presenter := presenterFor(t, i18n.LangEnUS)
	subs := Subscriptions{live()}
	menu := presenter.buildMenu(subs, presenter.StatusText(subs.Active(), now), now)
	last := menu[slices.IndexFunc(menu, func(item menuItem) bool {
		return item.row.Label == "Providers"
	}):]
	options := presenter.navigation(subs, now)
	if len(options) != len(last) {
		t.Fatalf("options = %d items, the menu's last group %d", len(options), len(last))
	}
	for i := range options {
		if options[i].row != last[i].row || options[i].kind != last[i].kind {
			t.Errorf("option %d = %+v, menu has %+v", i, options[i].row, last[i].row)
		}
	}
}

func TestPanelEqualityDecidesARedraw(t *testing.T) {
	p := presenterFor(t, i18n.LangEnUS)
	sub := reading(fiveHour(78, 2*time.Hour+54*time.Minute), weekly("anthropic:weekly_all", 52, 3*days))
	drawn := p.buildPanel(Subscriptions{sub}, "", now)

	if !p.buildPanel(Subscriptions{sub}, "", now).equal(drawn) {
		t.Error("an identical rebuild differs, so every tick would reset the panel's focus")
	}
	if p.buildPanel(Subscriptions{sub}, "", now.Add(2*time.Minute)).equal(drawn) {
		t.Error("a panel whose ages moved on equals the one drawn, so it would never be redrawn")
	}

	meter := slices.IndexFunc(drawn.lines, func(line panelLine) bool { return line.bar != nil })
	changes := map[string]func(*panel){
		"refresh caption": func(pl *panel) { pl.refresh = "Refresh" },
		"options caption": func(pl *panel) { pl.options = "More" },
		"a line's text":   func(pl *panel) { pl.lines[0].row.Detail = "v9" },
		"a line's kind":   func(pl *panel) { pl.lines[0].kind = panelTitle },
		"a line fewer":    func(pl *panel) { pl.lines = pl.lines[:len(pl.lines)-1] },
		"a bar's fill":    func(pl *panel) { pl.lines[meter].bar = &panelBar{fill: 0.9, pace: drawn.lines[meter].bar.pace} },
		"a bar's tone":    func(pl *panel) { pl.lines[meter].bar = &panelBar{fill: drawn.lines[meter].bar.fill, tone: toneMuted} },
		"a bar removed":   func(pl *panel) { pl.lines[meter].bar = nil },
	}
	for name, change := range changes {
		changed := drawn
		changed.lines = slices.Clone(drawn.lines)
		change(&changed)
		if changed.equal(drawn) || drawn.equal(changed) {
			t.Errorf("%s: panels compare equal", name)
		}
	}
}

func TestThePanelStatesTheSessionsNotice(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	rejected := i18n.For(i18n.LangEnUS).Text(i18n.RefreshRejected)
	states := func() bool {
		return slices.ContainsFunc(s.panel(s.subscriptions(), now).lines, func(line panelLine) bool {
			return line.row.Label == rejected
		})
	}

	rec.accept = false
	s.perform(action{kind: refreshAction})
	if !states() {
		t.Error("panel does not state the rejected refresh")
	}
	s.pollUpdated()
	if states() {
		t.Error("panel still states the rejection after the next poll")
	}
}
