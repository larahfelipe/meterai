package tray

import (
	"time"

	"github.com/larahfelipe/meterai/internal/config"
	"github.com/larahfelipe/meterai/internal/i18n"
)

// session carries out every menu choice, so what a click does is asserted on
// any host. Each platform drives it from its UI thread alone; it has no locks.
type session struct {
	presenter *Presenter
	providers []ProviderWiring
	save      func(config.Config) error
	// notice replaces the status line until the next poll update.
	notice string
}

func newSession(wiring Wiring) *session {
	return &session{
		presenter: NewPresenter(wiring.Config),
		providers: wiring.Providers,
		save:      wiring.SaveSettings,
	}
}

func (s *session) subscriptions() Subscriptions {
	return readSubscriptions(s.providers, nil)
}

func (s *session) menu(subs Subscriptions, now time.Time) []menuItem {
	status := s.notice
	if status == "" {
		status = s.presenter.StatusText(subs.Active(), now)
	}
	return s.presenter.buildMenu(subs, status, now)
}

func (s *session) panel(subs Subscriptions, now time.Time) panel {
	return s.presenter.buildPanel(subs, s.notice, now)
}

func (s *session) pollUpdated() {
	s.notice = ""
}

// perform reports whether the app should exit. Choosing the value already in
// force writes nothing, not even an identical document.
func (s *session) perform(act action) (quit bool) {
	cfg := s.presenter.Config()
	switch act.kind {
	case quitAction:
		return true
	case refreshAction:
		if refreshProviders(s.providers) {
			s.notice = ""
			break
		}
		s.notice = s.presenter.catalog.Text(i18n.RefreshRejected)
	case setIntervalAction:
		if act.interval != time.Duration(cfg.PollInterval) {
			s.changeSettings(WithInterval(cfg, act.interval))
		}
	case setLanguageAction:
		if act.lang != s.presenter.catalog.Lang() {
			s.changeSettings(WithLanguage(cfg, act.lang))
		}
	case setWarnAction:
		if act.percent != cfg.UsageAlerts.WarnAtPercent {
			s.changeSettings(WithWarnThreshold(cfg, act.percent))
		}
	case setCriticalAction:
		if act.percent != cfg.UsageAlerts.CriticalAtPercent {
			s.changeSettings(WithCriticalThreshold(cfg, act.percent))
		}
	}
	return false
}

// changeSettings persists a changed document and only then applies it (§3.5).
func (s *session) changeSettings(changed config.Config, err error) {
	if err == nil {
		err = s.save(changed)
	}
	if err != nil {
		s.notice = s.presenter.catalog.Text(i18n.SettingsSaveFailed)
		return
	}
	s.presenter = NewPresenter(changed)
	for _, provider := range s.providers {
		provider.Controller.SetInterval(time.Duration(changed.PollInterval))
	}
	s.notice = ""
}

type cliDocument uint8

const (
	accountDocument cliDocument = iota + 1
	preferencesDocument
)

// readSubscriptions reads both CLI documents independently, so one failing
// hides only its own rows. report, when non-nil, is told of each failure.
func readSubscriptions(providers []ProviderWiring, report func(cliDocument, error)) Subscriptions {
	subs := make(Subscriptions, 0, len(providers))
	for _, provider := range providers {
		account, accountErr := provider.CLI.Account()
		prefs, prefsErr := provider.CLI.Preferences()
		if report != nil {
			if accountErr != nil {
				report(accountDocument, accountErr)
			}
			if prefsErr != nil {
				report(preferencesDocument, prefsErr)
			}
		}
		subs = append(subs, Subscription{
			Vendor:      provider.Controller.Vendor(),
			State:       provider.Controller.State(),
			Account:     account,
			Preferences: prefs,
		})
	}
	return subs
}
