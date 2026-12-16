# meterAI — engineering guide

Windows notification-area and macOS menu bar monitor for AI subscription usage quotas. Go 1.26
(go.mod names the exact patch; the vulnerability gate in CI forces it forward whenever the standard
library it shipped with gets a disclosed CVE), module `github.com/larahfelipe/meterai`. One binary.
The Windows release has no CGO and is cross-compiled on Linux/WSL; the macOS menu bar glue is cgo and
is built on a Mac. Developed and tested on Linux/WSL.

This file is the contract for changing the code: architecture, invariants, conventions and the bar a
change has to clear. [README.md](README.md) is the user-facing document — what the app does, how to
build it, how to configure it — and states the footprint promises in §3.1 to users. When a change
makes either document wrong, fix it in the same commit.

---

## 1. Commands

```sh
go test -short -race ./...     # offline, deterministic — the default loop
go test -race ./...            # also hits each vendor's live endpoint the host has credentials for
go vet ./...
GOOS=windows go vet ./...      # REQUIRED before calling any change done
GOOS=darwin go vet ./...       # the macOS build without cgo; the menu bar glue needs a Mac
gofmt -l .                     # must print nothing

CGO_ENABLED=0 GOOS=windows GOARCH=amd64 \
  go build -trimpath -ldflags="-s -w -H=windowsgui" -o dist/meterAI.exe ./cmd/meterai

# on a Mac only: cgo compiles tray_darwin.m against AppKit
go build -trimpath -ldflags="-s -w" -o dist/meterAI ./cmd/meterai

go run ./cmd/meterai           # headless: prints each poll to stderr (tray_other.go)
go generate ./internal/tray    # after changing a //sys line in syscall_windows.go

# the Windows build's own tests, executed here through WSL binfmt
CGO_ENABLED=0 GOOS=windows GOARCH=amd64 go test -c -o /tmp/cred.exe ./internal/credential && /tmp/cred.exe
```

**A clean local run does not prove the shipping build compiles.** `singleton_windows.go`,
`locate_windows.go`, `tray_windows.go` and `cmd/meterai/fatal_windows.go` are excluded from every Linux build, vet and test, so
`GOOS=windows go vet ./...` is not optional. WSL binfmt executes `GOOS=windows go test -c` binaries
here, which is how `locate_windows_test.go` and `tray_windows_test.go` run. `singleton_windows.go`
has no tests at all, and `tray_windows_test.go` covers the struct layouts and the native menu build
but not the message loop; that is the largest known hole in the suite, and anything moved out of
them into pure code closes part of it. `zsyscall_windows.go` is generated; never edit it by hand.

`tray_darwin.go` and `tray_darwin.m` (`darwin && cgo`) compile on no host but a Mac: no local
command here proves them, and the `validate-macos` CI job is the only check they get. The Go side can
still be type-checked on Linux by building `./internal/tray` with `-overlay`, swapping the Objective-C
for C stubs of `tray_darwin.h`. Without cgo, darwin builds the headless `tray_other.go` instead.

`CGO_ENABLED=0` is a requirement for every target but the macOS menu bar, not a convenience: it is
what allows cross-compilation with no C toolchain. That one exception links only the system's own
AppKit. Never add a dependency that needs CGO.

### 1.1 What CI runs, and what it cannot

`.github/workflows/ci.yml` is §9.8 executed on every push and pull request against `master`. It
holds no build knowledge of its own: the compile step is the release command above, character for
character, and changing one without the other is the drift the duplication exists to make visible.

It differs from the local loop in five ways, each deliberate:

- A `windows-2022` job runs `go test -short ./...` natively, which is the only way the
  Windows-tagged tests run without WSL binfmt. It omits `-race`, since that would pull a C toolchain
  onto the runner to re-check code the Linux job already raced.
- A `macos-15` job vets, races, links and scans the build with cgo on, which is the only place the
  menu bar glue compiles at all. Its binary is not published: there is no macOS release artifact.
- The binary is compiled twice and the two results compared, because README promises a byte-identical
  executable per commit and a promise nothing checks is a wish. The second build is a separate job on
  a fresh runner with the build cache disabled: on one machine, back to back, `-trimpath` has already
  removed every variable the comparison could have caught. `GOTOOLCHAIN: local` is what keeps it
  meaningful either way — a silently downloaded compiler is a different binary. Both jobs run the
  release command character for character, `-o` included, so what they compare is a digest rather
  than two files with different names.
- `govulncheck` runs against the host target, against `GOOS=windows` and on the macOS runner, for
  the same reason `go vet` runs per target: the `_windows.go` and `_darwin` files are invisible to a
  host-target analysis. It is pinned to a
  version, never `@latest`, so the gate cannot change meaning between two runs of one commit.
- The live tests never run: `-short` everywhere, because CI holds no vendor credential and never will.

Only `publish` waits on all of it. The build itself is gated on nothing, because it consumes no
output of the validators and parking it behind the slowest runner only delayed the release; a pull
request that fails a lint still produces a binary to inspect. The consequence is that an artifact
existing does not imply the commit passed — `publish` is the only place that may draw that
conclusion, and it is the only place that does.

On `master` it then replaces the `edge` prerelease with the artifact it just validated — downloaded,
not rebuilt, so the published bytes are the bytes that passed. What proves they are is a digest the
build job published as a job *output*: the `.sha256` sidecar travels inside the artifact, so anything
able to substitute the binary can substitute the sidecar with it, and `sha256sum -c` alone would
prove only that the archive did not corrupt in transit. The sidecar is still checked, for the one
thing it can establish — that the file users download agrees with the hash they download beside it.

`build` also attests the binary's provenance (`actions/attest-build-provenance`, Sigstore-signed through
this run's own OIDC identity, no key this repository holds or could leak) and is the only job carrying
`id-token: write` and `attestations: write` — a job's `permissions:` block replaces the workflow-level
default rather than adding to it, so those two scopes exist nowhere else, including `publish`, which
only serves what `build` already signed. Every `uses:` in the file names a 40-hex commit SHA rather than
a tag, with the tag it resolved to at pinning time kept as a trailing comment: a tag is the one thing in
this pipeline its owner, not this repository, controls the meaning of, and repointing it would run
inside a job holding this repository's `GITHUB_TOKEN`.

The tag is `edge` rather than `master` because a tag sharing a branch's name makes every later
`git rev-parse master` ambiguous. Publishing is delete-then-create: `gh release edit` cannot move an
existing tag, so an amended release would go on naming the commit that first created it. That is also
why a push is never cancelled mid-run (`cancel-in-progress` is true for pull requests only) — a run
killed between the delete and the create leaves no release at all. The pair is retried as a unit for
the same reason, each attempt re-running the delete: the window between them is the one state README
says cannot exist, and re-running the delete is also what absorbs the `422` the API returns while a
just-deleted tag ref is still propagating.

---

## 2. Architecture

### 2.1 Layering

```
credential.Cache ─┬→ provider/usageapi ─┬→ poll.Poller ─┬→ tray → i18n
                  │    ↑ Endpoint from  │               │
                  │    provider/anthropic, provider/openai
                  └→ identity.Cache ────────────────────┘
                          ↘ internal/quota ↙

one tray.ProviderWiring per vendor: {Controller, CLIReader}. A vendor package
is a description, not a client: it supplies a usageapi.Endpoint, a decoder for
that vendor's response, and its own credential.RelPath + credential.Decoder
paired behind NewCredentialCache. Both the HTTP conversation (usageapi) and the
discovery/WSL enumeration (credential) stay one implementation shared by every
vendor.
```

Dependencies flow one way and converge on `internal/quota`, which imports no project package —
changing it changes every layer above it. `cmd/meterai/main.go` is the only place that knows how the
pieces connect; nothing below it learns a file path, a vendor or a platform it does not own.

### 2.2 Packages

| Package | Owns | Must not know about |
|---|---|---|
| `internal/quota` | the vendor-neutral model, the fetch-error taxonomy, the local escalation thresholds, the `Provider` interface | anything in this project |
| `internal/credential` | locating and caching a CLI credential file by a vendor-supplied `RelPath`; WSL enumeration; the `Decoder` contract | vendors, HTTP, the UI, any one vendor's on-disk schema, any one vendor's CLI name |
| `internal/provider/usageapi` | the one HTTP conversation every usage endpoint is: bearer token, expiry guard, status→`FetchErrorKind` taxonomy, bounded read, drain | any vendor; which URL, which headers, which document |
| `internal/provider/<vendor>` | one vendor's `usageapi.Endpoint`, its response shape, its `RelPath` and `credential.Decoder` | WSL, the config file, the UI, HTTP mechanics |
| `internal/poll` | cadence, backoff, published state | vendors, the UI |
| `internal/identity` | the two CLI-owned documents (account, preferences) | vendors, the UI |
| `internal/config` | the settings document and its validation | the UI, providers |
| `internal/i18n` | every user-visible string, one catalogue per language | providers (it keys on `MeterID`) |
| `internal/tray` | presentation and the Windows and macOS menus | how any value was obtained |
| `internal/trayicon` | the icon resource the notification area draws | any project package other than `internal/quota` |

Vendor-specific knowledge stops inside `internal/provider/<vendor>/`. Never name that directory
`vendor`: Go silently drops such a directory from build, vet and tests with no warning.

### 2.3 Pure code and platform glue

`internal/tray/format.go`, `outlook.go`, `bar.go`, `settings.go`, `menu.go`, `panel.go`, `session.go` and
`internal/trayicon` are pure and fully tested on any host. `_windows.go`, `_darwin.go`/`.m` and `_other.go`/`_unix.go`
files are glue: they
draw what the pure side laid out, hand back the action chosen, and are not testable here. Every
decision that produces visible text or pixels, and every decision about what a click does, belongs
on the pure side.

### 2.4 Outside the graph

`internal/buildinfo` is a leaf holding the product name and version, so the outbound User-Agent and
the menu's heading cannot claim two different things. The binary carries no Windows version
resource and no embedded manifest: Task Manager and the property sheet show it by file name alone,
and it runs as invoker because that is the platform default for an unmanifested executable, not
because anything declares it. Per-monitor DPI awareness is set at run time
(`SetProcessDpiAwarenessContext`) for the same reason; before Windows 10 1703 the call does not
exist and the process stays DPI-unaware.

---

## 3. Invariants that span files

### 3.1 The footprint is a ceiling, not a default

This app handles someone's credentials, so what it touches has to stay small enough to state in one
paragraph. README states this to users; widening any item makes that section wrong.

- `wsl.exe --list --running --quiet` on Windows, with that fixed argument list, `CREATE_NO_WINDOW`
  and resolved to its absolute path under the system directory (`windows.GetSystemDirectory`) rather
  than through `PATH`, is **the only process it may ever create**; on macOS it creates none. Nothing
  is executed inside a distribution; home directories are listed over UNC.
- Credential discovery and re-reads never start a stopped WSL distribution: the native file is
  probed before WSL is enumerated, only running distributions are listed, and a resolved or pinned
  path inside one that is not running is left unread (`credential.loadWithoutBoot`).
- Any name enumerated from another operating system passes `isPlainName` before it becomes part of a
  path, so a distribution or directory named `..\..\something` cannot reach outside the tree.
- One network destination per configured provider, and each is that vendor's own API.
- Files written: the config document (by way of `config.json.tmp`, renamed over it), and off Windows the empty `meterAI.lock` beside it, which
  `singleton` flocks (not in `$TMPDIR`: macOS purges files there left unopened for three days). The
  icon reaches the system in memory. No registry write, no startup or login item, no service, no
  scheduled task or launch agent, no shortcut.
- No dynamic code loading of its own, and no elevation: it carries no manifest requesting one, so
  Windows runs it as invoker by default (§2.4). Every Win32 procedure is resolved from the system
  directory (`windows.NewLazySystemDLL`), never through the DLL search path.

### 3.2 Never write to the credential file

No OAuth flow, no refresh, no rewrite — for any vendor. Anthropic's `refresh_token` rotates on use,
so refreshing here would invalidate the copy the CLI holds and log the user out of their CLI; OpenAI's
`auth.json` carries the same shape of risk in its own `tokens.refresh_token`. Expiry degrades instead:
`quota.Unauthorized` → `poll.DegradedInterval` → `quota.FetchError.RenewHint` naming that vendor's own
CLI command (`claude`, `codex login`) in the message the UI shows.

`credential.Secret` redacts through `String`, `GoString` and `MarshalJSON`, enforced by a test. There
is exactly **one** `Reveal()` call in the whole tree — the `Authorization` header in
`usageapi.Client.Fetch` — and collapsing the vendors onto that one client is what keeps it at one:
a second copy of the request-building code is a second place a token can be put somewhere it does
not belong. A vendor's `Endpoint.Headers` hook runs *before* the fixed headers precisely so it
cannot displace that one, and `usageapi.Decoder` is handed the plan label rather than the
credentials, so no response parser ever holds a token. Each vendor's `credential.Decoder`
(`anthropic.DecodeCredentials`, `openai.DecodeCredentials`) decodes only the fields that vendor's
provider actually uses — naming a refresh or ID token in that struct would materialize a long-lived
secret in this process for no purpose. Never put a secret on a command line, never retain one past
its use.

Reading it is a different matter, and is priced like §4's documents. A file on this host is read
on every `Token`, which is what makes a renewal or a new sign-in reach the next poll; a file inside
a WSL distribution is held until its token nears expiry, because opening it can start the
distribution. Either way a token the vendor answers with 401 or 403 is handed back through
`CredentialSource.Reject`, and the next poll reads the file before it sends anything: the CLI may
already have written the replacement, and offering a refused token until it expires only repeats
the refusal.

`internal/credential` names no vendor's CLI, not even in an error string: it serves every vendor,
and the command that renews a given credential travels to the user through
`quota.FetchError.RenewHint`, which the provider sets. An expiry message naming `claude` would tell
an OpenAI user to run the wrong program.

### 3.3 `FetchError.Kind` drives both the cadence and the message

It is the single input to the retry policy (`poll.backoff`) and to the user-facing text
(`tray.humanizeError`), so misclassifying one produces a wrong cadence *and* a wrong instruction.

| Kind | Poller reaction |
|---|---|
| `Unauthorized`, `Protocol` | `max(DegradedInterval, interval)` — waiting cannot fix these |
| `RateLimited` | `max(Retry-After, interval)`, with `Retry-After` itself bounded at 24 h |
| `Transient` | doubles per consecutive failure, capped at `MaxBackoff` — or at the configured interval when the user chose a slower one |

**Backoff may never poll sooner than the configured cadence.** A ceiling below the interval turns
backoff into the one thing it exists to prevent. A manual refresh is held to `ManualRefreshFloor`
and, after a `RateLimited` poll, to the `NextPollAt` the vendor's `Retry-After` set. One accepted
while a poll is in flight, or before one begins, is answered by that poll rather than queued behind
it: otherwise a click during the first poll, before any floor exists, costs the vendor a second
request the moment the first returns.

`credential.FailureKind` is a parallel taxonomy: `Absent`/`Unreadable` mean "try the next candidate"
(`credential.IsAbsent`), the rest mean "stop and tell the user".

### 3.4 The 300 s poll floor

Asserted in three places that behave differently: `poll.New` and `poll.Poller.SetInterval` silently
raise a faster interval (callers may go slower, never faster), while `config.Validate` rejects one
with a message. Change all or none. `tray.IntervalPresets` never offers a cadence below it, and a
test asserts every preset survives `config.Validate`.

### 3.5 A settings change is persisted before it is applied

The tray derives a whole document through one `tray.With*` function per setting, which validate the
entire config rather than the changed field, then persists it through `Wiring.SaveSettings` — the
tray never learns the config path. Only after the write succeeds does the change reach the poller
and the presenter, so the menu can never show a state that is not on disk. A new cadence governs the
delay computed after the next poll; a timer already waiting is never cut short. A new threshold, by
contrast, reclassifies the reading already on screen: the icon is redrawn from the same state as
soon as the change is saved.

Adding a setting is adding a `With*`, an action kind `session.perform` dispatches to it, and its row
and choices in `settingsMenu`. Nothing else in the tray learns about it.

### 3.6 Persisted keys versus display text

`quota.MeterID` (`<vendor>:<kind>`) and each vendor's `VendorKey` are keys: stable across releases
even if the vendor renames its own field, the identifier `internal/i18n` looks a label up under, and
the key `config.Config.Providers` is indexed by — `main.go` uses the constant rather than a literal
so the three cannot drift apart.
`Snapshot.Product` is the opposite — display text the provider owns ("Claude"), free to change,
never a key. Product branding belongs in the provider package, not in `internal/i18n`, because it is
vendor knowledge and is identical in every language.

### 3.7 Meter order is load-bearing

It sets menu row order and decides which meters survive the tooltip budget (§3.13) and the
`maxMeterRows = 6` bound on menu rows. Never sort it, never build it by iterating a map. It also decides
which row states a shared reset countdown: `Presenter.MeterRows` suppresses one that repeats the row
immediately above, so reordering moves the countdown to a different row.

### 3.8 The menu is rebuilt on every open, in four groups

`buildMenu` lays the whole menu out from current state each time it opens, as a `menuItem` tree the
platform glue only draws. A row with nothing to say is absent, never blank, and `joinGroups` puts a
separator only between two non-empty groups, so none opens or closes a menu or bounds nothing.
On macOS it is the right click's; a plain click opens the panel (§3.15).

Separators split the first level into what the app is, what it is currently reading, how fresh
that reading is, and where to go next:

```
meterAI                                     v0.1.0  ← the app, fixed, never hidden
──────────────────────────────────────────────────
Anthropic                               Claude Pro  ← the active provider
Opus • High Effort                                  ← what its CLI is configured to use
Session (5h) · resets in 2h54      23%  ▄▄▁▁▁▁▁▁▁▁
Weekly (7d) · resets Sun 7:44 PM   74%  ▄▄▄▄▄▄▄▁▁▁
Weekly (7d) budget            ~24% a day until Sun  ← where usage is heading (§3.14)
──────────────────────────────────────────────────
Updated 1m ago · next in 3m
Refresh now
──────────────────────────────────────────────────
Providers                                        ▸  ← one entry per configured provider
Settings                                         ▸
Quit
```

Every row of the second group starts at the same margin — nothing is indented under the provider,
because stepping one row in and back out breaks the column of names the group is read down.

`HeaderRow` names the app rather than the provider, so the first group is never empty. **Only one
provider holds the first level**: `Subscriptions.Active` is that position — the first configured
provider — so it never moves between two openings and the first level stays one provider tall
however many are configured. Every other provider is reached through the list.

A provider is named twice and qualified once: `ProviderListRow` puts the vendor alone in the list, so
the list reads as a column of names, and `ProviderRow` heads that provider's own submenu with the
vendor *and* what it sells. Stating the plan on both the row that opens a submenu and the row behind
it is the same fact twice, one click apart.

With no provider wired, the reading group and the Providers entry are simply absent; the menu still
opens on the app, the status line, Settings and Quit.

**Windows popup menus have no per-item tooltip.** Hover help would have to be owner-drawn, so a row that cannot say what it means in its own caption
cannot say it at all. The tooltip catalogue keys do not exist for that reason.

**Every provider's own entry carries its own copy of the operational rows, not only the active
provider's.** `providerList` gives each provider the rows `ProviderRow`/`PreferencesRow`/`MeterRows`/
`OutlookRow`/`StatusText` produce for the active provider at the first level, from that provider's own
`Subscription`, followed by its `AccountRows`. This is what keeps a provider that never holds the
first level (every provider past the first, permanently — `Subscriptions.Active` never changes which
one that is) from being monitored with nothing to show for it: with two vendors configured, the
second one's actual quota figures exist nowhere else in the menu. The duplication for the *first*
provider — its rows appear both at the first level and again behind its own list entry — is accepted
rather than special-cased away, because suppressing it would make one provider's submenu a different
shape from every other's, and the list is read as a column of equivalent entries.

The status row is not optional the way the preferences and meter rows are: `StatusText` never
returns an empty string, so it is the one row every provider's submenu shows unconditionally, and it is what makes a
provider whose poll is failing — a rejected credential, an unreachable endpoint, a document that no
longer decodes — distinguishable from one that has simply never been asked. Without it, both look
identical: a name with nothing under it. A provider that is not the active one has no other row that
states this, since the first level's own status line describes only `Subscriptions.Active`.

The split that remains is by how often a value is read, not by which document supplied it: quota
figures and the configured model are operational state and are duplicated onto every provider's own
entry for exactly that reason; the fields that identify an account are consulted rarely and are read
by everyone watching a shared screen, so they alone stay behind the provider's entry and never reach
the first level at all. A test asserts no account field reaches the first level.

**A provider's submenu separates its account rows only when there are some.** The account group is
empty until the first identity read, and *permanently* for a vendor whose CLI keeps no such document
(`openai.NoIdentity`); `joinGroups` then drops the separator, so no submenu ends on a divider.
`TestProviderSubmenuSeparatesOnlyAnAccountThatExists` asserts both cases.

### 3.9 Menu row grammar, and where external text stops being data

Every row obeys one grammar: what it is on the left, what it currently reads on the right.
`tray.MenuRowTitle` puts the right column after `\t`, which Windows menus draw flush right; spaces
cannot align a column in a proportional font. Items are plain strings (no owner-draw), which is what
makes the shell's own tab handling apply — and also what rules out per-item font weight, size,
colour and animation. A readout is drawn disabled, so it is not mistaken for something to click, and
a choice carries the radio mark of an exclusive set. A row with nothing to put on the right carries no tab,
because an empty right column widens every other row. Because the gauge is a fixed width and the
column is flush right, the figures beside it align with no padding.

AppKit has no tab handling of its own, so `tray.MenuRowColumns` hands the macOS glue the same two
columns separately, and `mtMenuAlignColumns` sets a right-aligned tab stop past the widest row of
each menu. There a choice carries a checkmark, the platform's mark for the current item of a set.
Both functions share `menuColumns`; only the Win32 caption doubles `&`.

`MenuRowTitle` is also the last hop before the shell for text this app only reads — an account name,
an organization, a vendor's own meter label. `&` is consumed as a mnemonic marker, a control
character opens a spurious column break, a line or paragraph separator splits the row in two on
macOS, a `Cf` override reverses the row. Every field is neutralized there, and an i18n test asserts
no catalogue string needs it.

Length is settled at that same hop, by `maxMenuFieldRunes`. A display name and an organization are
the vendor's own profile response by way of the CLI's state document, and a utilization percentage is
a JSON number with no stated range — `1e300` renders as three hundred digits. Nothing this app writes
comes near the bound; a caption wider than the screen is a popup menu nobody can use. The bound
applies *after* the substitutions above, because doubling every `&` is itself a way to grow a field.

### 3.10 The two usage-alert thresholds are an ordered pair, and the menu keeps them so

`quota.Thresholds` owns the whole rule — the defaults, the bounds, the
percent→`Severity` mapping and its validation — because that mapping is what
`Severity` means locally. `config.Config` composes one under `usageAlerts` and
adds nothing to it; anything that classifies a reading goes through
`cfg.UsageAlerts.SeverityFor`, and nothing anywhere carries a threshold of its
own. `Config.UnmarshalJSON` also reads the flat `warnAtPercent`/`criticalAtPercent`
of earlier releases, so an upgrade never silently reverts a tuned pair.

`CriticalAtPercent` must be **strictly above** `WarnAtPercent`: `SeverityFor`
tests critical first, so an equal pair is a warning level that exists in the
settings and can never be displayed.

`tray.WarnPresets`/`CriticalPresets` are one list with the one end each cannot
hold removed, and `tray.WithWarnThreshold`/`WithCriticalThreshold` take the
chosen value and step the *other* threshold to the adjacent preset when the pair
would otherwise invert. That is what keeps a rejection unreachable through the
UI: a Windows popup menu has no per-item hover text (§3.8), so a greyed item
cannot say why it is greyed, and an error line in place of a choice the menu
itself offered is worse than moving a companion the user can see move. Both
parent rows carry their value, and both lists are ticked from the saved document,
because one of them moved without being clicked.

### 3.11 Numbers

**Money never passes through `float64`**: `quota.Money` is minor units and `Exponent` is
presentation only. **`Percent` is not clamped at 100** in the model — a vendor's overage figure is
preserved; only `trayicon.Render` and `tray.progressBar` clamp, for display, and they quantize by
the same rule so the icon and the menu can never disagree. The macOS panel's bar (`barFill`) is
continuous rather than quantized, but agrees with both at the ends: nothing used is empty, anything
used shows (`minBarFill`), and 100 or more is full.

### 3.12 Concurrency and time

- **`tray.Run` must own the main goroutine.** On Windows it locks its thread, which owns the window,
  its message queue and every menu shown from it. AppKit accepts calls on the process's main thread
  alone, so `tray_darwin.go` locks the main goroutine there in `init`, before `main` runs. Poll
  signals and cancellation reach that thread only as posted messages (`PostMessage`, or a block on
  the main dispatch queue). `updates` is a capacity-1 *signal* rather than a queue — the UI re-reads
  `Controller.State()`, so a coalesced signal cannot show stale data.
- **Nothing the UI calls may block on I/O it did not ask for.** `credential.Cache.Source()` is
  atomic precisely because discovery can hold the cache lock for as long as starting a stopped WSL
  distribution, and the tray reads it on every update. `identity.Cache` is the same shape for the
  same reason: its accessors answer from an `atomic.Pointer`, the read runs on a goroutine of its
  own, and a caller that asks before one has landed is told the answer is not known yet. The
  goroutine is injected (`Cache.run`) so the caching rules are asserted inline, the way the clocks
  below are.
- **An announcement may only follow a real change.** `identity.Cache` redraws the UI when its
  documents change, and that redraw is what asks for them again. Announcing every read — which
  comparing errors by identity would do, since each failed read mints a new value — would make the
  UI schedule the read that notified it, forever.
- **A wait is measured on two clocks.** Go's timers run on the monotonic clock, which macOS and
  Linux stop while the machine sleeps, so a five-minute wait begun before a night's sleep would end
  five minutes after waking. `Poller.wait` also checks the wall clock every `wakeCheck` and polls
  once it is past `NextPollAt`, still held to `ManualRefreshFloor` on the monotonic clock so a clock
  set forward cannot bring polls closer than a click could. For the same reason `State.UpdatedAt`
  and `NextPollAt` carry no monotonic reading: an age computed from one would leave out the sleep.
- **A decoder's panic fails its own provider.** Both decoders a vendor supplies parse a document
  nobody publishes a schema for, so `usageapi.Client` recovers a response decoder's panic into
  `Protocol` and `credential.Load` a credential decoder's into `Malformed`: a shape nobody
  anticipated must not take every other provider and the UI down with it. Neither quotes the
  panic's value, which may carry the bytes being parsed.
- **Time is injected, never called:** `Poller.now`/`after`/`ticker`, `credential.Cache.now`/`after`, `usageapi.Client.now`
  — which is also what reaches each vendor's decoder as `observedAt`, so no decoder calls the clock
  either — and explicit `now` parameters throughout `internal/tray`. Keep new code in this shape or
  its tests become clock-dependent.

### 3.13 The tooltip has 127 UTF-16 units, and no line may lose its figure

`NOTIFYICONDATAW.szTip` is 128 WCHARs, which the shell honours only for an icon that set
`NOTIFYICON_VERSION_4` through `NIM_SETVERSION` — the glue does after every add, including after
Explorer restarts. That leaves **127 UTF-16 code units plus the terminator**, and everything past
them is discarded silently, mid-line. That is why `maxTooltipUnits = 127`, counted in UTF-16 units
because a character outside the Basic Multilingual Plane costs two, and why the tooltip is a
different composition from the menu rather than a copy of it: the reset countdowns and the gauges
are dropped.

`joinWithinBudget` includes a meter line whole or not at all. A meter line cut mid-way loses the
figure at the end of it and reads exactly like a meter that reported none, which is the one
misreading this text must not produce. The trailing status line is prose and is elided instead,
because a sentence still reads when cut short. The outlook line (§3.14) leads and is held to the
same rule as a meter line: it is the one line that says what to expect next, so it outranks the
meters it is drawn from.

Its ages and projections are measured from `now`, so on Windows the text is composed again when
the pointer reaches the icon (`WM_MOUSEMOVE` on the tray callback) and handed to the shell only if
it changed. A timer would redraw it every minute for a tooltip nobody is reading.

### 3.14 A reading is a past observation, and what the menu infers from it says so

A reading is what the vendor said at `Snapshot.ObservedAt`; the menu is read later, and after a
failed poll much later. A window whose reset falls between the two (`Snapshot.Lapsed`) describes an
allowance that no longer exists: its row keeps its name, says how long ago it reset, and shows `—`
with no gauge, and neither the icon nor the outlook counts it. Without this, polls failing across a
session reset leave a red icon and a full gauge on a window that is empty. The menu is laid out when
it opens, but the icon is drawn only when told to, so the poller republishes its state, unchanged
and without fetching, at the first `wakeCheck` after a window in it resets.

`OutlookRow` states one fact per provider, in this order:

1. **A full window** — the one that frees up last, since work resumes only when it does — with when
   it frees up, or `using credits` when `Snapshot.OverageAvailable` says work carries on past it.
2. **A window that runs out before it resets**, at the average rate since it opened
   (`Utilization.RunsOutAt`). The projection is anchored at `ObservedAt`, never at `now`, so an old
   reading cannot stretch the rate; it needs `Utilization.Window`, and is withheld for the first
   tenth of the window, where one burst would read as a rate.
3. **The daily budget** of the fullest window at least a day from its reset.

On a failed poll only the first survives. A full window stays full until its reset whatever happened
since; a rate and a remainder are read off a figure that may have moved.

A reset at least a day away is stated as a weekday and time rather than a countdown, up to six
calendar days ahead — on the seventh the weekday is today's again and no longer says which one.
`nearDay` counts on the local calendar rather than in 24-hour steps, so a daylight-saving change
cannot carry a reset onto today's weekday. Weekday names and the clock layout come from the
catalogue (`Catalog.Weekday`, `Catalog.Clock`): Go's are English only.

### 3.15 On macOS a click opens the panel, and the menu stays one click away

A plain click on the menu bar item, or VoiceOver's press, toggles a popover that `buildPanel` lays
out; a right click or a Control-click opens the menu of §3.8. On Windows every click opens the menu.

The panel is every provider at once, in configured order, each card made of the rows that
provider's own menu entry carries (§3.8) minus its account rows: the panel is what anyone glancing
at the screen sees, so it follows the first level's rule, and a test asserts it. Its text passes
through `MenuRowColumns`, so §3.9's neutralization and length bound hold there too. Its _Options_
button opens `navigation`, the menu's last group, which keeps every setting and every account row
reachable without a right click.

A meter's bar takes its colour from the reading's `Severity` and is muted on a stale state, as the
icon greys. Its pace mark is `Utilization.Elapsed` at `ObservedAt`, anchored where the outlook is
(§3.14), and absent when the window's length is unknown. A lapsed window has no bar. The bar is not
an accessibility element: the figure beside it is text, and the outlook says what the mark implies.

The panel is rebuilt when it opens, after every poll while it is shown, and every 30 s while it is
shown, which keeps its ages current. A rebuild identical to the one on screen (`panel.equal`) is not
drawn: replacing the views resets keyboard and VoiceOver focus.

---

## 4. The CLI's own documents

`identity.Cache` takes the credential path from `credential.Cache` rather than resolving a home
directory, which is what keeps the account shown in the menu tied to the subscription being polled.
It reads two documents, and **when it re-reads them is decided by what the read costs**, which is the
second thing it takes from `credential.Cache`: `SourceIsRemote()` reports whether the credential file
is served by another operating system. `identity` never learns what that system is — it reads the
price off that one call, and the knowledge of what a `\\wsl.localhost` path is stays in
`internal/credential`, which owns it.

- `.claude.json` (the account) at most once per credential token, whatever the price, since it
  changes only on re-authentication and the CLI caches remote feature flags in the same file.
  `credential.Cache.Generation()` is what says the token changed: a sign-in as somebody else
  rewrites both files in place, so the path alone would go on naming the previous account over the
  new one's usage. A re-read that draws the same rows is recorded but not announced.
- `.claude/settings.json` (the configured model and effort) on every call **from a local source**,
  where the price is an open and a model changed in the CLI should reach the menu on the next poll.
- From a **remote** source, neither is re-read on a cadence. Opening a path under a WSL distribution
  starts that distribution if it is stopped, and a five-minute cadence would keep another operating
  system awake to redraw a decorative row. `credential.Cache` already refuses to open the
  credential itself in a stopped distribution for exactly this reason; a caption must not undo that.

`Cache.Invalidate()` is what re-reads a remote source, and it is reached from the Refresh command and
from nowhere else: the click turns a possible virtual-machine boot from a cost the app imposes into
one the user asked for. It re-reads **both** documents, the account included, because from a remote
source the token itself is held between reads (§3.2) and a sign-in there is seen only once something
reads the credential again. The rule lives in `tray.refreshProviders` rather than beside the
widgets, so the one behaviour behind that click is testable on any host, and it invalidates only the
providers that accepted the poll: re-reading for a poll that will not happen pays the boot for
nothing.

Both are read independently, both reads are size-bounded, and every failure is non-fatal: one
document failing hides its own rows only, and polling continues either way.

**Neither the model nor the effort exists remotely**, and the local file gives a *default*, not what
a session is running: the CLI resolves that from a runtime `/model`, an environment variable and
project-level settings, none of which this app can observe. `lastModelUsage` in the state document is
worse still, being per project directory and written at session end. `settings.json` also holds an
`env` block that can carry other services' credentials, so only the two fields are decoded and no
error path quotes the document.

Both values reach the menu title-cased, and only their first rune is touched: the rest is what the
user typed and may carry capitals that matter. The row is a caption rather than a quotation of the
file, and `opus` beside a column of capitalized window names reads as a defect. The effort does not
travel alone either — `High` names no setting by itself, so it is interpolated into the `EffortLevel`
catalogue entry, and the two are joined into one row rather than given a label column each.

---

## 5. Adding a provider

**A vendor package is a description, not a client.** `quota.Provider` is implemented once, by
`usageapi.Client`; `internal/provider/<name>/` supplies the three things that are actually this
vendor's, and writes no HTTP of its own:

```go
func Endpoint() usageapi.Endpoint          // URL, RenewHint, optional Headers hook, Decode
func New(usageapi.CredentialSource, *http.Client) *usageapi.Client
func NewCredentialCache(configuredPath string) *credential.Cache
```

That split is not tidiness. Everything on the shared side drives either the retry cadence or what the
user is told to do — misclassifying a status is a wrong cadence *and* a wrong instruction (§3.3) —
and the rest of it (the expiry guard, the read bound, the body drain) is the kind of thing a copy
gets subtly wrong the third time. Written once, it is asserted once, in
`internal/provider/usageapi`; a vendor package's own tests assert its `Endpoint` and its decoder,
because those are what no shared test can see.

The core does not change, and neither does the menu: `main.go` appends a `tray.ProviderWiring` — that
vendor's poller and its `CLIReader` — to `Wiring.Providers`, and the provider list allocates one
entry per element (§3.8). Nothing in `internal/tray` counts providers or assumes there is one.

The contract:

- No field of the remote response is mandatory. These endpoints are undocumented and change without
  notice. An unrecognizable document is an error from `Decode`, which `usageapi` turns into
  `Protocol` — never a panic, never a zero value passing as valid.
- **Bound anything the response can grow.** The read itself is bounded by `usageapi`, but a decoder
  is still handed vendor-controlled numbers: `openai.maxRelativeReset` exists because a relative
  reset large enough to overflow `time.Duration` comes back negative and renders as a countdown that
  has already elapsed, and `parseDollarString` validates its own digits because `strconv` accepts
  signs the wire format does not.
- `MeterID` uses the vendor prefix and stable values (§3.6). A meter's `Label()` is the vendor's own
  kind string, not display text: `internal/i18n` translates by `MeterID` and falls back to that raw
  kind, which is what lets a window a vendor adds tomorrow appear without a code change.
- `Snapshot.Product` is what the vendor sells; `Endpoint.Vendor` is the key, and it is the same
  string `cfg.Providers` is keyed by.
- Meter order within the snapshot is significant (§3.7): build it positionally, never from anything
  with its own iteration order.
- `Utilization.Window` is the length of the rolling window, set only where the vendor states it
  (OpenAI's `limit_window_seconds`, bounded like a reset) or the window's identity fixes it
  (Anthropic's `group`). Leave it zero rather than guess: a window of unknown length gets no pace and
  no budget, which is the right way to fail. `Snapshot.OverageAvailable` is set only when the vendor
  reports room to carry on past a full window; claiming it falsely hides the row that says work has
  stopped.
- A `Decoder` receives the bytes, the plan label off the credential file, and the injected clock —
  never the credentials. A parser for an undocumented remote document has no business holding a
  bearer token.
- The package supplies its own `credential.RelPath` (the CLI's config directory and file name) and a
  `credential.Decoder` (that CLI's on-disk schema, decoding only the fields the provider uses — never
  a refresh or ID token, per §3.2). The two are paired behind `NewCredentialCache` rather than passed
  separately from `main.go`: crossing one vendor's path with another's decoder type-checks, and the
  result is an app that silently monitors nothing.
- `Endpoint.URL` is a constant. It is never built from a response or a config value: that is what
  keeps the bearer token from reaching a destination the user's settings could redirect it to.
- Ship a fixture reproducing the real response, including fields whose value is null, so schema
  drift is caught offline.
- A vendor whose CLI keeps no local account document supplies a `tray.CLIReader` that says so
  (`openai.NoIdentity`), rather than leaving the field nil.

---

## 6. Conventions

- Every user-visible string resolves through `internal/i18n`. `en-US` is the default catalogue and
  `pt-BR` is opt-in through the config file; a string literal reaching the UI directly is a defect.
  Code, comments and identifiers are English.
- Comments carry invariants, security assumptions, platform constraints and non-obvious reasoning
  only. Match the existing density: no mechanical comments, no transitory notes, no commented-out
  code, and no reference to a document expected to disappear.
- Named constants documented with the measurement or platform limit that justifies the value
  (`maxTooltipUnits`, `borderWidth`, `maxCredentialBytes`). No bare literals.
- Errors are typed where the caller must branch on them (`quota.FetchError`, `credential.Failure`)
  and wrapped with `%w` otherwise. No sentinel string matching, no swallowing, no log-and-continue.
- Resources are released with `defer` at the point of acquisition. No leaked descriptors, goroutines
  or timers.
- Live tests are gated on `testing.Short()` (`live_e2e_test.go`, `live_discovery_test.go`).
- `go.mod` states the real dependency graph; run `go mod tidy` when imports change.

---

## 7. Security requirements

The credential invariants in §3.1 and §3.2 are the floor, not the whole rule.

- No secret, token, path-derived identifier or account detail reaches a log line, an error message,
  a temporary file, or a command line — not even truncated.
- Every external input surface states where it is validated and what it does on rejection. **Bound
  every read** from a file, a socket or a child process: an undocumented producer can always grow
  its output.
- Never resolve an executable through `PATH`, and never build a path from a name that has not been
  validated as a single component.
- **Never make a permanent change to the user's environment without explicit prior approval:**
  registry keys, startup entries, services, scheduled tasks, shortcuts, files outside this app's own
  config directory. When a feature needs one, stop, explain why, list the alternatives, and wait.
- Every file the app creates has a single documented purpose and is described in README. Nothing is
  written that no feature reads.
- Nothing in this codebase may resemble what an EDR classifies as malicious: no persistence, no
  injection, no hooking, no dynamic code loading, no elevation, no covert channel, no collection of
  anything the user did not ask to see.

---

## 8. Testing

Every behaviour ships with tests covering, where they apply: the happy path, boundaries (empty,
single, maximum, off-by-one), error handling, invalid input, regressions for defects already fixed,
and the cases that would corrupt state or leak data.

Tests are deterministic, order-independent and share no mutable state; clocks, filesystem and
network are injected or stubbed. Assert observable behaviour, never an implementation detail — a
test whose only purpose is to execute a line is not a test.

---

## 9. Review checklist

Applied to every change, and the standard the codebase was audited against:

1. **Correctness first.** Does the change hold under the invariants in §3? Integer overflow,
   clock skew, partial failure and empty input are all in scope.
2. **Dead weight.** No unused function, type, constant, field or file; no duplicated logic; no
   abstraction without two concrete call sites or a layer boundary to sit on.
3. **Resource discipline.** Every open closed, every goroutine joined or cancelled, every read
   bounded, every lock released — and no lock held across I/O a caller did not ask for.
4. **Attack surface.** New process, path, file, network destination or environment variable? It has
   to survive §3.1 and §7, or it does not land.
5. **Leakage.** Nothing sensitive in errors, logs, temp files or command lines.
6. **Layering.** Did a package just learn about a vendor, WSL, Windows or a file format outside its
   own responsibility? That is a design error, not a detail.
7. **Cost.** Simplicity, readability and maintainability outrank cleverness. New behaviour slots
   into the existing seams — `quota.Provider`, `CredentialSource`, injected clocks, the pure/glue
   split — rather than reshaping them.
8. **Proof.** `gofmt -l .`, `go vet ./...`, `GOOS=windows go vet ./...`, `go test -short -race ./...`
   and the Windows-tagged tests through binfmt, before calling anything done.
