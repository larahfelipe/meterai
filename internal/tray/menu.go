package tray

import (
	"time"

	"github.com/larahfelipe/meterai/internal/i18n"
)

// maxMeterRows bounds one provider's meters: a vendor can add windows without
// notice, and a menu taller than the screen scrolls the first rows out of view.
const maxMeterRows = 6

type itemKind uint8

const (
	readout itemKind = iota + 1
	command
	choice
	submenu
	separator
)

// actionKind's zero value is a readout's: it asks nothing.
type actionKind uint8

const (
	refreshAction actionKind = iota + 1
	quitAction
	setIntervalAction
	setLanguageAction
	setWarnAction
	setCriticalAction
)

// action is a value rather than a closure so a menu can be compared and
// asserted, and the platform layer maps an identifier back to it.
type action struct {
	kind     actionKind
	interval time.Duration
	lang     i18n.Lang
	percent  float64
}

// menuItem is one entry of the popup menu. The menu is rebuilt each time it
// opens, so an entry with nothing to say is absent rather than hidden or blank.
type menuItem struct {
	kind     itemKind
	row      Row
	checked  bool
	action   action
	children []menuItem
}

// buildMenu lays out the four groups of §3.8. status opens the third group.
func (p *Presenter) buildMenu(subs Subscriptions, status string, now time.Time) []menuItem {
	active := subs.Active()

	reading := readouts(p.ProviderRow(active), p.PreferencesRow(active))
	reading = append(reading, readouts(meterRows(p.MeterRows(active, now))...)...)
	reading = append(reading, readouts(p.OutlookRow(active, now))...)

	return joinGroups(
		readouts(p.HeaderRow()),
		reading,
		[]menuItem{
			{kind: readout, row: Row{Label: status}},
			{kind: command, row: Row{Label: p.catalog.Text(i18n.MenuRefresh)}, action: action{kind: refreshAction}},
		},
		p.navigation(subs, now),
	)
}

// navigation is where to go next: the last group of the menu, and the whole of
// the menu the panel's options button opens.
func (p *Presenter) navigation(subs Subscriptions, now time.Time) []menuItem {
	items := make([]menuItem, 0, 3)
	if list := p.providerList(subs, now); len(list) > 0 {
		items = append(items, menuItem{
			kind: submenu, row: Row{Label: p.catalog.Text(i18n.MenuProviders)}, children: list,
		})
	}
	return append(items,
		p.settingsMenu(),
		menuItem{kind: command, row: Row{Label: p.catalog.Text(i18n.MenuQuit)}, action: action{kind: quitAction}},
	)
}

// providerList gives every provider its own copy of the operational rows,
// followed by the account fields the first level never shows (§3.8).
func (p *Presenter) providerList(subs Subscriptions, now time.Time) []menuItem {
	entries := make([]menuItem, 0, len(subs))
	for _, sub := range subs {
		name := p.ProviderListRow(sub)
		if name == (Row{}) {
			continue
		}
		operational := readouts(p.ProviderRow(sub), p.PreferencesRow(sub))
		operational = append(operational, readouts(meterRows(p.MeterRows(sub, now))...)...)
		operational = append(operational, readouts(p.OutlookRow(sub, now))...)
		operational = append(operational, menuItem{kind: readout, row: Row{Label: p.StatusText(sub, now)}})
		entries = append(entries, menuItem{
			kind:     submenu,
			row:      name,
			children: joinGroups(operational, readouts(p.AccountRows(sub)...)),
		})
	}
	return entries
}

func (p *Presenter) settingsMenu() menuItem {
	alerts := p.cfg.UsageAlerts
	warn := make([]menuItem, 0, len(alertPresets))
	for _, preset := range WarnPresets() {
		warn = append(warn, choiceItem(percentText(preset), preset == alerts.WarnAtPercent,
			action{kind: setWarnAction, percent: preset}))
	}
	critical := make([]menuItem, 0, len(alertPresets))
	for _, preset := range CriticalPresets() {
		critical = append(critical, choiceItem(percentText(preset), preset == alerts.CriticalAtPercent,
			action{kind: setCriticalAction, percent: preset}))
	}
	current := time.Duration(p.cfg.PollInterval)
	intervals := make([]menuItem, 0, len(intervalPresets))
	for _, preset := range IntervalPresets() {
		intervals = append(intervals, choiceItem(p.IntervalLabel(preset), preset == current,
			action{kind: setIntervalAction, interval: preset}))
	}
	languages := make([]menuItem, 0, len(i18n.Available()))
	for _, lang := range i18n.Available() {
		languages = append(languages, choiceItem(lang.NativeName(), lang == p.catalog.Lang(),
			action{kind: setLanguageAction, lang: lang}))
	}

	return menuItem{kind: submenu, row: Row{Label: p.catalog.Text(i18n.MenuSettings)}, children: []menuItem{
		{kind: submenu, row: p.UsageAlertsRow(), children: []menuItem{
			{kind: submenu, row: p.WarnThresholdRow(), children: warn},
			{kind: submenu, row: p.CriticalThresholdRow(), children: critical},
		}},
		{kind: submenu, row: p.IntervalRow(), children: intervals},
		{kind: submenu, row: p.LanguageRow(), children: languages},
	}}
}

func choiceItem(label string, checked bool, act action) menuItem {
	return menuItem{kind: choice, row: Row{Label: label}, checked: checked, action: act}
}

func meterRows(rows []Row) []Row {
	return rows[:min(len(rows), maxMeterRows)]
}

func readouts(rows ...Row) []menuItem {
	items := make([]menuItem, 0, len(rows))
	for _, row := range rows {
		if row == (Row{}) {
			continue
		}
		items = append(items, menuItem{kind: readout, row: row})
	}
	return items
}

// joinGroups puts a separator only between two non-empty groups.
func joinGroups(groups ...[]menuItem) []menuItem {
	var items []menuItem
	for _, group := range groups {
		if len(group) == 0 {
			continue
		}
		if len(items) > 0 {
			items = append(items, menuItem{kind: separator})
		}
		items = append(items, group...)
	}
	return items
}
