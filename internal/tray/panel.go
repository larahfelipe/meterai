package tray

import (
	"math"
	"slices"
	"time"

	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/quota"
)

// minBarFill keeps any non-zero use visible on a panel bar, the rule
// progressBar and the icon apply: barely started has to look different from
// not started at all.
const minBarFill = 0.02

type panelKind uint8

const (
	panelHeader  panelKind = iota + 1 // the app and its release
	panelTitle                        // a provider and what it sells
	panelCaption                      // secondary text: preferences, a status, a notice
	panelMeter                        // a window, its figure, and its bar when it has one
	panelOutlook                      // where a provider's usage is heading
	panelDivider                      // between two groups
)

// tone is what a bar's colour means; each platform picks the colour.
type tone uint8

const (
	toneNormal tone = iota
	toneWarning
	toneCritical
	toneMuted
)

// panel is the window a click on the menu bar item opens: every provider at
// once, each with the rows its own menu entry carries, drawn with real bars.
// The popup menu stays, behind the options button, for everything that is not a
// reading.
type panel struct {
	lines []panelLine
	// refresh and options label the two buttons at its foot.
	refresh string
	options string
}

type panelLine struct {
	kind panelKind
	row  Row
	bar  *panelBar
}

// panelBar is a meter's bar in fractions of its width.
type panelBar struct {
	fill float64
	// pace marks where the reading would stand had the window been used evenly,
	// or is negative when the window's length or reset cannot place it.
	pace float64
	tone tone
}

// buildPanel lays out one card per provider, in configured order. Like the
// first level of the menu, it carries no account field (§3.8): the panel is
// what anyone glancing at the screen sees.
func (p *Presenter) buildPanel(subs Subscriptions, notice string, now time.Time) panel {
	lines := []panelLine{{kind: panelHeader, row: p.HeaderRow()}}
	for _, sub := range subs {
		if card := p.panelCard(sub, now); len(card) > 0 {
			lines = append(lines, panelLine{kind: panelDivider})
			lines = append(lines, card...)
		}
	}
	if notice != "" {
		lines = append(lines, panelLine{kind: panelDivider}, panelLine{kind: panelCaption, row: Row{Label: notice}})
	}
	return panel{
		lines:   lines,
		refresh: p.catalog.Text(i18n.MenuRefresh),
		options: p.catalog.Text(i18n.PanelOptions),
	}
}

func (p *Presenter) panelCard(sub Subscription, now time.Time) []panelLine {
	if p.ProviderListRow(sub) == (Row{}) {
		return nil
	}
	lines := []panelLine{{kind: panelTitle, row: p.ProviderRow(sub)}}
	if prefs := p.PreferencesRow(sub); prefs != (Row{}) {
		lines = append(lines, panelLine{kind: panelCaption, row: prefs})
	}
	rows := meterRows(p.MeterRows(sub, now))
	for i, row := range rows {
		line := panelLine{kind: panelMeter, row: Row{Label: row.Label, Detail: row.Detail}}
		if row.Gauge != nil {
			line.bar = barFor(row.Gauge, sub.State.Snapshot.Meters[i], sub.State.Snapshot.ObservedAt, sub.State.IsStale())
		}
		lines = append(lines, line)
	}
	if outlook := p.OutlookRow(sub, now); outlook != (Row{}) {
		lines = append(lines, panelLine{kind: panelOutlook, row: outlook})
	}
	return append(lines, panelLine{kind: panelCaption, row: Row{Label: p.StatusText(sub, now)}})
}

// barFor draws a gauge at the instant it was read, so the pace mark and the
// fill describe the same moment. A reading no longer being confirmed is muted,
// as the icon greys.
func barFor(gauge *Gauge, meter quota.Meter, observedAt time.Time, stale bool) *panelBar {
	bar := &panelBar{fill: barFill(gauge.Percent), pace: -1, tone: toneFor(gauge.Level)}
	if stale {
		bar.tone = toneMuted
	}
	if window, ok := meter.(*quota.Utilization); ok {
		if share, ok := window.Elapsed(observedAt); ok {
			bar.pace = share
		}
	}
	return bar
}

// barFill clamps for display only, as progressBar does: the figure beside the
// bar keeps a vendor's overage.
func barFill(percent float64) float64 {
	switch {
	case math.IsNaN(percent) || percent <= 0:
		return 0
	case percent >= 100:
		return 1
	default:
		return max(percent/100, minBarFill)
	}
}

func toneFor(level quota.Severity) tone {
	switch level {
	case quota.SeverityCritical:
		return toneCritical
	case quota.SeverityWarning:
		return toneWarning
	default:
		return toneNormal
	}
}

func (pl panel) equal(other panel) bool {
	return pl.refresh == other.refresh && pl.options == other.options &&
		slices.EqualFunc(pl.lines, other.lines, func(a, b panelLine) bool {
			if a.kind != b.kind || a.row != b.row || (a.bar == nil) != (b.bar == nil) {
				return false
			}
			return a.bar == nil || *a.bar == *b.bar
		})
}
