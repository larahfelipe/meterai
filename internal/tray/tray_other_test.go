//go:build !windows && !(darwin && cgo)

package tray

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/larahfelipe/meterai/internal/config"
	"github.com/larahfelipe/meterai/internal/i18n"
	"github.com/larahfelipe/meterai/internal/identity"
	"github.com/larahfelipe/meterai/internal/poll"
	"github.com/larahfelipe/meterai/internal/quota"
)

// bare is the subscription of a provider that has polled but whose CLI documents
// were never read, which is the state on a machine where that CLI has never run.
func bare() Subscription {
	return Subscription{Vendor: "anthropic", State: liveState()}
}

func TestRenderWritesEveryMeterAndTheStatusLine(t *testing.T) {
	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{bare()}, now)

	lines := strings.Split(strings.TrimSuffix(out.String(), "\n"), "\n")
	// Commands and choices are not printed, and with no CLI documents neither
	// preferences nor account rows appear.
	if len(lines) != 19 {
		t.Fatalf("output has %d lines, want 19:\n%s", len(lines), out.String())
	}
	if !strings.Contains(lines[1], now.Format("2006-01-02")) {
		t.Errorf("banner = %q, want the observation instant", lines[1])
	}
	if !strings.Contains(lines[2], AppName) || !strings.Contains(lines[2], versionPrefix) {
		t.Errorf("heading = %q, want the app and its release", lines[2])
	}
	if !strings.Contains(lines[3], "Anthropic") || !strings.Contains(lines[3], "Claude Pro") {
		t.Errorf("provider = %q, want the vendor and the plan", lines[3])
	}
	if !strings.Contains(lines[4], "Session (5h)") || !strings.Contains(lines[4], "23%") {
		t.Errorf("meter line = %q", lines[4])
	}
	if !strings.Contains(lines[6], "Updated") {
		t.Errorf("status line = %q", lines[6])
	}
	if lines[7] != "  Providers" {
		t.Errorf("provider list heading = %q", lines[7])
	}
	// The list entry names the vendor alone; the qualifier belongs to the row
	// heading its submenu, one level in.
	if lines[8] != "      Anthropic" {
		t.Errorf("list entry = %q, want the vendor alone, one level in", lines[8])
	}
	if !strings.HasPrefix(lines[9], "          Anthropic") || !strings.Contains(lines[9], "Claude Pro") {
		t.Errorf("submenu heading = %q, want the plan, two levels in", lines[9])
	}
	// The provider's own submenu carries its own copy of the meter rows, the
	// same two lines the first level already showed for it.
	if !strings.Contains(lines[10], "Session (5h)") || !strings.Contains(lines[10], "23%") {
		t.Errorf("submenu meter line = %q", lines[10])
	}
	if !strings.Contains(lines[11], "Weekly (7d)") || !strings.Contains(lines[11], "74%") {
		t.Errorf("submenu meter line = %q", lines[11])
	}
	// The provider's own submenu restates its own status too, the same line the
	// first level already showed for it.
	if !strings.Contains(lines[12], "Updated") {
		t.Errorf("submenu status line = %q", lines[12])
	}
	if lines[13] != "  Settings" {
		t.Errorf("settings heading = %q", lines[13])
	}
	// The usage-alert group states the pair, and each threshold restates its own
	// half one level in, exactly as the menu does.
	if !strings.Contains(lines[14], "75%") || !strings.Contains(lines[14], "90%") {
		t.Errorf("usage alerts line = %q, want both thresholds", lines[14])
	}
	if !strings.Contains(lines[15], "75%") || !strings.Contains(lines[16], "90%") {
		t.Errorf("threshold lines = %q, %q", lines[15], lines[16])
	}
	if !strings.Contains(lines[17], "5 min") || !strings.Contains(lines[18], "English (US)") {
		t.Errorf("settings lines = %q, %q", lines[17], lines[18])
	}
}

// A label that overruns the column pushes its own value out of line.
func TestRenderLabelColumnHoldsEveryLabelOfALivePoll(t *testing.T) {
	for _, lang := range i18n.Available() {
		presenter := presenterFor(t, lang)
		var walk func(items []menuItem, depth int)
		walk = func(items []menuItem, depth int) {
			for _, item := range items {
				if item.row.Detail != "" || item.row.Gauge != nil {
					label := strings.Repeat(nestedIndent, depth) + item.row.Label
					if width := utf8.RuneCountInString(label); width > labelWidth {
						t.Errorf("%s: %q is %d columns, over the %d the values align at", lang, label, width, labelWidth)
					}
				}
				walk(item.children, depth+1)
			}
		}
		sub := live()
		walk(presenter.buildMenu(Subscriptions{sub}, presenter.StatusText(sub, now), now), 0)
	}
}

func TestRenderWritesTheAccountBehindItsProvider(t *testing.T) {
	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{live()}, now)

	for _, want := range []string{"Claude Pro", "Opus • High Effort", "Sample", "sample@example.com", "Sample Org"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not carry %q:\n%s", want, out.String())
		}
	}
}

// A provider that never holds the first level — every provider past the
// first, permanently, by construction (§3.8) — must still show its own quota
// figures somewhere, or its subscription is monitored but invisible. They show
// up behind its own entry in the provider list, the same rows the active
// provider carries at the first level.
func TestRenderShowsANonActiveProvidersOwnMeters(t *testing.T) {
	second := Subscription{
		Vendor: "openrouter",
		State: poll.State{Snapshot: &quota.Snapshot{
			Vendor: "openrouter", Plan: "team",
			Meters: []quota.Meter{&quota.Utilization{
				MeterID: "openrouter:session", Name: "session", Percent: 61,
			}},
		}},
	}

	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{live(), second}, now)

	// The reading belongs behind the second provider's own entry, not floating
	// anywhere in the output: cut everything up to its list entry and assert the
	// figure appears only after that point.
	beforeSecondEntry, behindSecondEntry, found := strings.Cut(out.String(), "  Openrouter\n")
	if !found {
		t.Fatalf("output does not list the second provider:\n%s", out.String())
	}
	if !strings.Contains(behindSecondEntry, "session") || !strings.Contains(behindSecondEntry, "61%") {
		t.Errorf("the second provider's own meter does not appear behind its entry:\n%s", out.String())
	}
	// And nowhere before it. The figure is what has to stay put, not just the
	// vendor name: a reading that leaks upward is attributed to the active
	// provider, which is worse than the omission this test exists for.
	if strings.Contains(beforeSecondEntry, "61%") {
		t.Errorf("a non-active provider's reading reached the first level:\n%s", beforeSecondEntry)
	}
}

// A non-active provider whose poll is failing has no meters to show, which is
// exactly what a provider that has never been polled at all also looks like —
// unless its own status line says why. This is what actually lets "no
// credential found" be told apart from "not implemented yet" for a second
// provider, since nothing else in its submenu differs between the two.
func TestRenderShowsANonActiveProvidersOwnFailure(t *testing.T) {
	second := Subscription{
		Vendor: "openai",
		State: poll.State{LastError: &quota.FetchError{
			Kind: quota.Unauthorized, Vendor: "openai", RenewHint: "codex login",
			Err: errors.New("no candidate path holds CLI credentials"),
		}},
	}

	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{live(), second}, now)

	_, behindSecondEntry, found := strings.Cut(out.String(), "  Openai\n")
	if !found {
		t.Fatalf("output does not list the second provider:\n%s", out.String())
	}
	if !strings.Contains(behindSecondEntry, "codex login") {
		t.Errorf("the second provider's own submenu does not say why it has nothing to show:\n%s", out.String())
	}
}

// The provider list is what a second vendor appears in, so it is rendered from
// the whole slice rather than from the active subscription alone. The first
// level still describes one provider: only the list grows.
func TestRenderListsEveryConfiguredProviderAndReadsTheFirst(t *testing.T) {
	second := Subscription{
		Vendor:  "openrouter",
		State:   poll.State{Snapshot: &quota.Snapshot{Vendor: "openrouter", Plan: "team"}},
		Account: &identity.Account{DisplayName: "Second"},
	}

	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{live(), second}, now)

	for _, want := range []string{"Openrouter", "Team", "Second"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not list the second provider's %q:\n%s", want, out.String())
		}
	}
	// The meters at the first level belong to the active provider alone, so the
	// second provider contributes no reading there.
	head, _, _ := strings.Cut(out.String(), "Updated")
	if strings.Contains(head, "Openrouter") {
		t.Errorf("the first level describes a provider other than the active one:\n%s", head)
	}
}

func TestRenderBeforeTheFirstPollWritesNoReading(t *testing.T) {
	var out bytes.Buffer
	render(&out, presenterFor(t, i18n.LangEnUS), Subscriptions{{Vendor: "anthropic"}}, now)

	// Nothing has been read yet, so every meter row is absent.
	if got := strings.Count(out.String(), "\n"); got != 15 {
		t.Errorf("output has %d lines: %q", got, out.String())
	}
	if !strings.Contains(out.String(), "Polling…") {
		t.Errorf("output = %q, does not disclose that no reading exists yet", out.String())
	}
	// The vendor key is known before the first poll; nothing the poll would have
	// supplied may be invented alongside it. The settings block below is not part
	// of that claim — its figures are the thresholds, which are known from the
	// config file and are the one place a percentage legitimately precedes a poll.
	readings, settings, found := strings.Cut(out.String(), "Usage alerts")
	if !found {
		t.Fatalf("output = %q, does not reach the settings block", out.String())
	}
	for _, unwanted := range []string{"Claude", "%"} {
		if strings.Contains(readings, unwanted) {
			t.Errorf("output = %q, invents %q before the first poll", out.String(), unwanted)
		}
	}
	// And the thresholds are stated in full even so, because they describe how the
	// first reading will be classified rather than a reading of their own.
	for _, want := range []string{"75%", "90%"} {
		if !strings.Contains(settings, want) {
			t.Errorf("settings block %q does not state the threshold %q", settings, want)
		}
	}
}

func TestRunRendersOnceAndUnwindsWithTheContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := run(ctx, &out, Wiring{
		Config:  config.Default(),
		Updates: make(chan struct{}),
		Providers: oneProvider(stubCLI{
			account: &identity.Account{DisplayName: "Sample"},
			prefs:   &identity.Preferences{Model: "opus", EffortLevel: "high"},
		}),
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run() = %v, want context.Canceled", err)
	}
	// The first reading is printed before the loop, so a cancelled context still
	// produces output rather than exiting silently.
	for _, want := range []string{"Claude Pro", "Sample", "Opus", "High Effort"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output does not carry %q: %q", want, out.String())
		}
	}
}

// The two documents are read independently, so one failing must not hide the
// other's rows or stop the poll from being reported.
func TestRunReportsAnUnreadableDocumentWithoutStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := run(ctx, &out, Wiring{
		Config:  config.Default(),
		Updates: make(chan struct{}),
		Providers: oneProvider(stubCLI{
			accountErr: errors.New("state document is unreadable"),
			prefs:      &identity.Preferences{Model: "opus"},
		}),
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run() = %v, want context.Canceled", err)
	}
	if !strings.Contains(out.String(), "account details unavailable") {
		t.Errorf("output does not disclose the failure: %q", out.String())
	}
	// The settings document was readable, so its row survives the other's failure.
	if !strings.Contains(out.String(), "Opus") {
		t.Errorf("output lost the preferences row: %q", out.String())
	}
	// Quota figures must survive an account that cannot be read.
	if !strings.Contains(out.String(), "Session (5h)") {
		t.Errorf("output lost the meter rows: %q", out.String())
	}
}

// "This document declares nothing" is the steady state for a CLI installed but
// never signed in, and the permanent one for a vendor that keeps no such
// document at all. renderNow runs on every update, so reporting those would put
// the same two lines on stderr every poll for the life of the process — which is
// how the failures that are real get buried.
func TestRunStaysSilentAboutADocumentThatSimplyDeclaresNothing(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := run(ctx, &out, Wiring{
		Config:  config.Default(),
		Updates: make(chan struct{}),
		Providers: oneProvider(stubCLI{
			accountErr: fmt.Errorf("CLI state document %q: %w", "/somewhere", identity.ErrNoAccount),
			prefsErr:   fmt.Errorf("CLI settings document %q: %w", "/somewhere", identity.ErrNoPreferences),
		}),
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run() = %v, want context.Canceled", err)
	}
	for _, unwanted := range []string{"account details unavailable", "CLI preferences unavailable"} {
		if strings.Contains(out.String(), unwanted) {
			t.Errorf("an expected absence was reported as a failure: %q", out.String())
		}
	}
	// The poll itself is still reported: only the two lines about documents that
	// were never going to say anything are suppressed.
	if !strings.Contains(out.String(), "Session (5h)") {
		t.Errorf("output lost the meter rows: %q", out.String())
	}
}

func TestRunReportsUnreadablePreferencesWithoutStopping(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	var out bytes.Buffer
	err := run(ctx, &out, Wiring{
		Config:  config.Default(),
		Updates: make(chan struct{}),
		Providers: oneProvider(stubCLI{
			account:  &identity.Account{DisplayName: "Sample", Email: "sample@example.com"},
			prefsErr: errors.New("settings document is unreadable"),
		}),
	})

	if !errors.Is(err, context.Canceled) {
		t.Fatalf("run() = %v, want context.Canceled", err)
	}
	if !strings.Contains(out.String(), "CLI preferences unavailable") {
		t.Errorf("output does not disclose the failure: %q", out.String())
	}
	for _, want := range []string{"Sample", "sample@example.com", "Session (5h)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("output lost %q to the other document's failure: %q", want, out.String())
		}
	}
}
