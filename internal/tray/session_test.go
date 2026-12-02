package tray

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/larahfelipe/meterai/internal/config"
	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/poll"
)

// recorder records the order the session reached the pollers and the config
// file in, which is what §3.5 is about.
type recorder struct {
	events  []string
	saved   []config.Config
	saveErr error
	accept  bool
}

type recordingController struct {
	stubController
	rec *recorder
}

func (c recordingController) Refresh() bool {
	c.rec.events = append(c.rec.events, "refresh "+c.vendor)
	return c.rec.accept
}

func (c recordingController) SetInterval(d time.Duration) {
	c.rec.events = append(c.rec.events, "interval "+c.vendor+" "+d.String())
}

func newRecordedSession(t *testing.T, cfg config.Config) (*session, *recorder) {
	t.Helper()
	rec := &recorder{accept: true}
	wiring := Wiring{
		Config: cfg,
		Providers: []ProviderWiring{
			{Controller: recordingController{stubController{vendor: "anthropic", state: liveState()}, rec}, CLI: stubCLI{}},
			{Controller: recordingController{stubController{vendor: "openai", state: liveState()}, rec}, CLI: stubCLI{}},
		},
		SaveSettings: func(changed config.Config) error {
			rec.events = append(rec.events, "save")
			if rec.saveErr != nil {
				return rec.saveErr
			}
			rec.saved = append(rec.saved, changed)
			return nil
		},
	}
	return newSession(wiring), rec
}

func statusLine(t *testing.T, s *session) string {
	t.Helper()
	menu := s.menu(s.subscriptions(), now)
	refresh := slices.IndexFunc(menu, func(item menuItem) bool { return item.action.kind == refreshAction })
	if refresh < 1 {
		t.Fatalf("menu has no refresh command after a status line: %+v", menu)
	}
	return menu[refresh-1].row.Label
}

func ticked(s *session, kind actionKind) []action {
	var found []action
	walkMenu(s.menu(s.subscriptions(), now), "", func(_ string, level []menuItem) {
		for _, item := range level {
			if item.kind == choice && item.action.kind == kind && item.checked {
				found = append(found, item.action)
			}
		}
	})
	return found
}

func TestQuitAsksTheHostToExit(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	if !s.perform(action{kind: quitAction}) {
		t.Error("quit did not ask the host to exit")
	}
	if len(rec.events) != 0 {
		t.Errorf("quit touched %q", rec.events)
	}
}

func TestASettingsChangeIsPersistedBeforeItIsApplied(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	if s.perform(action{kind: setIntervalAction, interval: 15 * time.Minute}) {
		t.Fatal("a settings change asked the host to exit")
	}

	want := []string{"save", "interval anthropic 15m0s", "interval openai 15m0s"}
	if !slices.Equal(rec.events, want) {
		t.Errorf("events = %q, want %q", rec.events, want)
	}
	if len(rec.saved) != 1 || time.Duration(rec.saved[0].PollInterval) != 15*time.Minute {
		t.Errorf("saved %+v, want the new interval", rec.saved)
	}
	if got := ticked(s, setIntervalAction); len(got) != 1 || got[0].interval != 15*time.Minute {
		t.Errorf("interval ticked = %+v, want the new one", got)
	}
}

func TestAnUnsaveableChangeLeavesEverythingAsItWas(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	rec.saveErr = errors.New("disk full")
	before := s.presenter.Config()

	s.perform(action{kind: setIntervalAction, interval: 30 * time.Minute})

	if !slices.Equal(rec.events, []string{"save"}) {
		t.Errorf("events = %q, want only the failed save", rec.events)
	}
	if got := s.presenter.Config(); got.PollInterval != before.PollInterval {
		t.Errorf("interval in force = %v, want it unchanged at %v", got.PollInterval, before.PollInterval)
	}
	if got := ticked(s, setIntervalAction); len(got) != 1 || got[0].interval != time.Duration(before.PollInterval) {
		t.Errorf("interval ticked = %+v, want the one still on disk", got)
	}
	if got := statusLine(t, s); got != i18n.For(i18n.LangEnUS).Text(i18n.SettingsSaveFailed) {
		t.Errorf("status line = %q, want the failure stated", got)
	}
	// The next poll's reading supersedes the notice.
	s.pollUpdated()
	if got := statusLine(t, s); !strings.HasPrefix(got, "Updated") {
		t.Errorf("status line after a poll = %q, want the reading's freshness", got)
	}
}

func TestChoosingTheValueInForceTouchesNothing(t *testing.T) {
	cfg := config.Default()
	s, rec := newRecordedSession(t, cfg)
	for _, act := range []action{
		{kind: setIntervalAction, interval: time.Duration(cfg.PollInterval)},
		{kind: setLanguageAction, lang: i18n.LangEnUS},
		{kind: setWarnAction, percent: cfg.UsageAlerts.WarnAtPercent},
		{kind: setCriticalAction, percent: cfg.UsageAlerts.CriticalAtPercent},
	} {
		s.perform(act)
	}
	if len(rec.events) != 0 {
		t.Errorf("choosing the values in force did %q", rec.events)
	}
}

func TestALanguageChangeRetitlesTheMenu(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	s.perform(action{kind: setLanguageAction, lang: i18n.LangPtBR})

	if len(rec.saved) != 1 || rec.saved[0].Language != string(i18n.LangPtBR) {
		t.Fatalf("saved %+v, want the new language", rec.saved)
	}
	menu := s.menu(s.subscriptions(), now)
	if !slices.ContainsFunc(menu, func(item menuItem) bool { return item.row.Label == "Configurações" }) {
		t.Errorf("menu after a language change = %+v, want it in pt-BR", menu)
	}
}

// §3.10: both lists tick the pair actually saved.
func TestAThresholdChangeTicksThePairSaved(t *testing.T) {
	s, rec := newRecordedSession(t, configWith(t, 75, 90))
	s.perform(action{kind: setWarnAction, percent: 90})

	if len(rec.saved) != 1 {
		t.Fatalf("saved %d documents, want 1", len(rec.saved))
	}
	saved := rec.saved[0].UsageAlerts
	if saved.WarnAtPercent != 90 || saved.CriticalAtPercent <= 90 {
		t.Fatalf("saved %+v, want warning 90 with critical carried above it", saved)
	}
	if got := ticked(s, setWarnAction); len(got) != 1 || got[0].percent != saved.WarnAtPercent {
		t.Errorf("warning ticked = %+v, want %v", got, saved.WarnAtPercent)
	}
	if got := ticked(s, setCriticalAction); len(got) != 1 || got[0].percent != saved.CriticalAtPercent {
		t.Errorf("critical ticked = %+v, want %v", got, saved.CriticalAtPercent)
	}
}

func TestARejectedRefreshIsAcknowledged(t *testing.T) {
	s, rec := newRecordedSession(t, config.Default())
	rec.accept = false
	s.perform(action{kind: refreshAction})

	if !slices.Equal(rec.events, []string{"refresh anthropic", "refresh openai"}) {
		t.Errorf("events = %q, want every provider asked", rec.events)
	}
	if got := statusLine(t, s); got != i18n.For(i18n.LangEnUS).Text(i18n.RefreshRejected) {
		t.Errorf("status line = %q, want the rejection stated", got)
	}

	rec.accept = true
	s.perform(action{kind: refreshAction})
	if got := statusLine(t, s); !strings.HasPrefix(got, "Updated") {
		t.Errorf("status line after an accepted refresh = %q, want the reading's freshness", got)
	}
}

func TestTheMenuReadsCurrentState(t *testing.T) {
	s, _ := newRecordedSession(t, config.Default())
	state := poll.State{}
	s.providers[0].Controller = stubController{vendor: "anthropic", state: state}
	if got := statusLine(t, s); got != "Polling…" {
		t.Errorf("status line = %q, want the provider's current state", got)
	}
}
