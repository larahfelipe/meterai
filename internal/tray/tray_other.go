//go:build !windows && !(darwin && cgo)

package tray

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/larahfelipe/meterai/internal/identity"
)

// Run prints each state change to stderr instead of drawing a tray icon, so the
// whole pipeline can be exercised on a host with no notification area.
func Run(ctx context.Context, wiring Wiring) error {
	return run(ctx, os.Stderr, wiring)
}

func run(ctx context.Context, w io.Writer, wiring Wiring) error {
	presenter := NewPresenter(wiring.Config)
	renderNow := func() {
		subs := readSubscriptions(wiring.Providers, func(document cliDocument, err error) {
			if !isDiagnosable(err) {
				return
			}
			switch document {
			case accountDocument:
				fmt.Fprintf(w, "meterAI: account details unavailable: %v\n", err)
			case preferencesDocument:
				fmt.Fprintf(w, "meterAI: CLI preferences unavailable: %v\n", err)
			}
		})
		render(w, presenter, subs, time.Now())
	}
	renderNow()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-wiring.Updates:
			renderNow()
		}
	}
}

// isDiagnosable leaves out a document that declares nothing: that is the steady
// state for a CLI never signed in, and reporting it would repeat every poll.
func isDiagnosable(err error) bool {
	return err != nil &&
		!errors.Is(err, identity.ErrNoAccount) &&
		!errors.Is(err, identity.ErrNoPreferences)
}

// render prints every row of the menu model that reads something, with
// nesting as indentation; nothing here can be clicked.
func render(w io.Writer, presenter *Presenter, subs Subscriptions, now time.Time) {
	fmt.Fprintf(w, "\n[%s]\n", now.Format(time.RFC3339))
	writeItems(w, presenter.buildMenu(subs, presenter.StatusText(subs.Active(), now), now), 0)
}

func writeItems(w io.Writer, items []menuItem, depth int) {
	for _, item := range items {
		switch item.kind {
		case readout:
			writeRow(w, item.row, depth)
		case submenu:
			writeRow(w, item.row, depth)
			writeItems(w, item.children, depth+1)
		case command, choice, separator:
		}
	}
}

const (
	// labelWidth fits the widest label of a live poll at the deepest nesting, a
	// meter row behind a provider's list entry.
	labelWidth   = 42
	nestedIndent = "    "
)

func writeRow(w io.Writer, row Row, depth int) {
	label := strings.Repeat(nestedIndent, depth) + neutralizeText(row.Label)
	detail := neutralizeText(row.Detail)
	switch {
	case row.Gauge == nil && detail == "":
		fmt.Fprintf(w, "  %s\n", label)
	case row.Gauge == nil:
		fmt.Fprintf(w, "  %-*s %s\n", labelWidth, label, detail)
	default:
		fmt.Fprintf(w, "  %-*s %4s  %s\n", labelWidth, label, detail, progressBar(row.Gauge.Percent))
	}
}
