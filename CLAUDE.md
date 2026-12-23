# Chores — notes for coding agents

Start with `README.md` for the quick pitch and setup; `docs/APP.md` has the
detailed feature, hosting, and architecture reference.

If you change the UI, check whether `docs/APP.md`'s description of it is
still true and update it in the same PR — its feature list is prose, so
nothing catches it going stale.

This file is only the delta: the things that have actually cost someone time
in this repo and that reading the code doesn't make obvious.

Two skills live in `.claude/skills/`: `run-local` (start the app against the
devauth test provider) and `verify-ui` (drive it in a browser and screenshot
it). A `SessionStart` hook in `.claude/hooks/` warms the Go caches.

## Toolchain

`mise` is not installed in agent sandboxes; the Makefile uses it when it's
there and plain `go`/`node` from `PATH` when it isn't, so every `make` target
works either way. To run the app, still use `scripts/dev-up.sh` /
`scripts/dev-down.sh` rather than `make dev`: they handle the process-group
teardown this repo's `go run` setup otherwise makes easy to get wrong
(`--fresh` wipes the dev database first). See the `run-local` skill.
`make test-data` (`.claude/skills/verify-ui/seed-demo-data.js`) then seeds
a family, children, a task, and completions spanning several months to test
against.

`go` is on `PATH`. `buf` is not: `gen/` is checked in, so you only need buf if
you edit `proto/chores/v1/chores.proto`.

A plain `node` is also assumed on `PATH` (mise-managed — see `mise.toml`),
needed for `node --check` below, `scripts/update-material-symbols.sh`, and
everything under `.claude/skills/verify-ui/`. Of those, only `screenshot.js`
needs a real browser (Chromium + Playwright; `verify-ui/lib.js` finds them
in the managed sandbox image or on a local machine — see the `verify-ui`
skill); `seed-demo-data.js` is plain `fetch()` against the Connect API and
needs nothing beyond Node itself.

## Verifying a change

```bash
make check       # go build, go vet, gofmt, go test, node --check web/*.js web/app/*.js
scripts/e2e.sh   # browser smoke test on its own ports and a throwaway DB
```

`scripts/e2e.sh` (`e2e/smoke.js`) logs in, ticks a chore off, checks the
balance and the kiosk, and fails on any console error. It runs in CI; run it
yourself after any frontend change, alongside looking at the screens you
touched (`verify-ui`). Add to it when you add a flow every family depends on.

**Server code reads the clock only through `nowUTC()`** (`internal/server/server.go`),
and tests compute "today" with it too, never `time.Now()`. CI reruns the server
tests with `CHORES_TEST_SHIFT_DAYS=1100`, moving that clock three years ahead,
so a test that only passes before one of its fixed dates fails immediately.
Run the same locally when touching dates: `CHORES_TEST_SHIFT_DAYS=1100 go test -count=1 ./internal/server/`.

**A family's "today" is `familyToday()`, not the UTC date** (`internal/server/timezone.go`).
Each family has a time zone, and anything that asks which calendar day it is
(a default due date, earned today, this week or month) must use it, or the
hours after midnight in Norway count as yesterday. On the client,
`todayStr()` follows the same zone.

**A test, or a seed script, can't complete a chore before its task existed.**
`CompleteTask` refuses dates the task isn't due on, so give the task a past
first: `backdateTask()` in Go tests, `.claude/skills/verify-ui/backdate.js`
in the demo seeders.

There is no linter beyond `go vet` and `gofmt`, no JS build step, and no
frontend unit tests. `node --check` catches syntax errors and the smoke test
covers one path. Between modules it checks nothing: a missing `export`
breaks every page load, but a missing import is a `ReferenceError` only
when that code path runs. So **any frontend change still needs to be looked at in a
real browser** — see the `verify-ui` skill.

## The server

- **Reads go through `s.ro`, writes and transactions through `s.db`.**
  `s.db` is the single write connection; `s.ro` is a read-only pool
  (`db.OpenReader`). Anything that can run inside a transaction takes a
  `querier` instead of either, because a read on `s.ro` can't see the
  transaction's uncommitted writes and one on `s.db` deadlocks against it.
- **`boundUserInFamily` is cached per request** (`withMembershipCache`, set
  up in `DashboardOrAuth`). A role change is visible from the next request,
  not later in the same one.
- **Sessions live in the `sessions` table** (`internal/auth/sessions.go`),
  hashed like personal access tokens; a restart doesn't log anyone out.
- **A new RPC must be classified for API keys.** Add it to
  `tokenMethodPermission` (`internal/server/tokenperms.go`) or to
  `tokenNeverAllowed` in its test; `TestTokenMethodPermission_CoversEveryRPC`
  fails until you do, and a key can't call an unlisted RPC.
- **Never make an outbound request to a user-supplied URL with
  `http.DefaultClient`.** Push endpoints go through `s.pushClient`
  (`pushsafety.go`), which refuses non-public addresses at dial time; reuse
  it for anything similar.

## The frontend

**No inline script, anywhere.** Every response carries a
Content-Security-Policy with `script-src 'self'` (`web/security.go`), so an
inline `<script>` block or an `onclick=`/`onerror=`-style attribute is
silently blocked in the browser. Page code lives in files (`theme.js` and
`icon-probe.js` in `<head>`, `boot.js`, `login.js`, `privacy.js`); wire
events with `addEventListener` or delegation — for a read-only field that
selects its value on click, just add `data-select-on-click`.
`web/security_test.go` fails on inline script in the pages, every app
module and the error page; anything new you embed needs adding to the
`//go:embed` line in `web/assets.go` and, if it's part of the shell,
`PRECACHE_URLS` in `web/sw.js`. Inline *styles* are allowed.

`web/` is vanilla HTML/CSS/JS with no framework and no build step. The app is
native ES modules in `web/app/` — a `state` object plus `render()`, which
tears down and rebuilds the entire DOM on every change. Open only the module
you need:

| module | what's in it |
| --- | --- |
| `main.js` | entry point (the only `<script type="module">`), boot, global listeners |
| `api.js` | `call()` — every Connect request — and `clientConfig` |
| `state.js` | `state`, its persisting setters, `loadFamilyData()` & co., auto-refresh, `isEditingSomething()` |
| `helpers.js` | `el()`, `escapeHtml()`, money/currency, theme, date helpers, task icons. **Imports nothing** — keep it a leaf |
| `shell.js` | `render()` and routing, app bar, tab bar, switchers, onboarding, user picker, QR/copy buttons, `resetTransientUiState()`, `rerenderPreservingFocus()` |
| `today.js` | Today tab (parents and kiosk) and a child's own checklist |
| `tasks.js` | Tasks tab: task list, add/edit sheet, icon search |
| `history.js` | History tab |
| `week.js` | the weekly summary: at the top of History, and a child's own on their page |
| `balance.js` | Balance tab |
| `goal.js` | savings goals: the card on a child's page, and the progress bar on Today and the kiosk |
| `family.js` | family management inside Settings |
| `settings.js` | Settings tab, kiosk dashboard key |
| `apikeys.js` | the API keys page (personal access tokens), opened from Settings |
| `push.js` | Web Push subscription glue |
| `dashboard.js` | the kiosk at `/dashboard` |

`i18n.js` and `qrcode.js` stay classic scripts loaded before the modules;
`t()`, `appName()`, `getLang()`, `qrcode()` and friends are globals, not
imports. Modules import each other in cycles (tabs call `render()`, `render()`
calls the tabs). That's fine inside functions, but code at a module's top
level must not touch an imported `const`/`let`: in a cycle it may not be
initialized yet, and the page renders blank. **A new module** needs a
`modulepreload` link in `index.html` and an entry in `PRECACHE_URLS`;
`web/assets_test.go` fails until both are there.

**Assets are compiled into the binary** via `//go:embed` in `web/assets.go`.
Editing anything under `web/` has no effect on an already-running server —
you must restart it. This is the most common way to make a correct change,
see no difference, and conclude the change was wrong.

**`el()` returns only the first element.** It builds a `<template>` and returns
`firstElementChild`, so passing it sibling nodes silently drops everything
after the first:

```js
el(`<h1>Title</h1><p>Subtitle</p>`)   // the <p> is discarded, no error
el(`<div><h1>Title</h1><p>Subtitle</p></div>`)  // correct
```

This has caused real bugs twice. Wrap multi-element markup.

**Everything user-supplied goes through `escapeHtml()`.** The whole UI is built
from template strings, so an un-escaped name or task title is an XSS hole.
Material Symbols are the one deliberate exception-ish case: they render as
ligature *text content*, so `escapeHtml` already makes them safe, and
`materialIconName()` additionally whitelists the character set.

**A full re-render steals focus** from whatever the user is typing in. Two
existing mechanisms handle this, and new code should reuse them rather than
reinvent: `rerenderPreservingFocus()` (restores focus and selection by element
id — this is what makes the History search box usable) and `isEditingSomething()`
(makes the background auto-refresh skip a tick while a field has focus).

**Transient UI state lives in module-level `let`s, not in `state`.** Which row
is expanded, which delete is awaiting confirmation, which task sheet is open —
these are deliberately not persisted or reacted to elsewhere.
`resetTransientUiState()` (`shell.js`) clears them on navigation. An imported
binding is read-only, so each module clears its own: add a new one to that
module's `reset…UiState()` (e.g. `resetTasksUiState()` in `tasks.js`), and
give a new module with transient state its own reset, called from
`resetTransientUiState()`. Another module can read one of these `let`s
but never assign it — that throws at runtime, not at `node --check`.

**Bump `CACHE_NAME` in `web/sw.js`** whenever you change a precached shell asset
(`app/*.js`, `app.css`, `i18n.js`, `login.html`, the page scripts, the manifest,
the icons). The
service worker is cache-first, so without a bump returning users get one stale
load of the old UI.

## Data conventions

- **Money is integer cents everywhere** (`priceCents`, `amountCents`,
  `balanceCents`). Never store or compare floats. `money()` formats the raw
  number; anywhere the UI shows an amount to a person, use `formatMoney()`
  instead — it adds the device's chosen currency symbol (Settings, default
  "None") ahead of `money()`'s output. That preference is client-only
  (`localStorage`, like the language choice) and never reaches the server,
  so server-side text (push notification bodies) can't include a symbol
  either — see the comment in `internal/server/push.go`.
- **Dates are `"YYYY-MM-DD"` strings.** Never `new Date(dateStr)` — that parses
  as UTC midnight and renders as the *previous day* in any timezone behind UTC.
  Build from the Y/M/D components instead; `formatDateStr()`, `dayBeforeStr()`
  and `mondayOfWeekStr()` all do this and exist for exactly this reason.
- **Cron day-of-week is the standard 0=Sunday..6=Saturday**, which is what
  `internal/scheduling` expects. The UI displays Monday-first purely as
  presentation — `DOW()` reorders the display without touching the stored
  numbering.
- An occurrence has no id of its own; `occurrenceKey()` (task + child + date)
  is its identity, mirroring the server's `completionKey`.

## i18n

Every user-facing string is a `t("some.key")` lookup resolved in `web/i18n.js`,
which holds four complete blocks: `en`, `nb` (Bokmål), `nn` (Nynorsk), and `sv`
(Swedish).

**Add every new key to all four blocks.** A key missing from one silently
falls back to English rather than erroring, so a half-translated UI looks
fine in testing and ships broken.

**The app's own name is translated too** — "Chores" in English, "Ukepenger"
in Bokmål, "Vekepengar" in Nynorsk, "Veckopeng" in Swedish — so never
hardcode it. Use `appName()` in JS. The name also has to reach three places
outside the rendered UI (the tab title, the iOS add-to-home-screen name, and
the PWA manifest an install reads); `applyAppName()` stamps all three, and
must be called again whenever the language changes.

Those names exist **twice**: as the `app.name` key in `web/i18n.js`, and in
`appNames` in `web/manifest.go`, which serves the manifest with a localized
name. The manifest is JSON served by Go and the UI is JS, so there is no shared
definition to point at — change one and you must change the other.

Only English and Bokmål have their own welcome-page screenshots
(`web/screenshots/`); `login.html` shows Nynorsk readers the Bokmål set and
Swedish readers the English one. Regenerate all of them with
`.claude/skills/verify-ui/welcome-shots.js` (on a fresh dev database)
whenever Today, Tasks or Balance changes.

## CSS

`web/app.css` is a mobile-first app shell — sticky app bar, bottom tab bar,
scrolling content between them — that widens into a centred desktop page above
760px. A few rules worth knowing before editing it:

- **Use the design tokens** (`--bg`, `--surface`, `--text`, `--muted`,
  `--border`, `--accent`, `--r-lg`, `--shadow-sm`, …). Every token has a dark
  variant under `prefers-color-scheme: dark`; a hardcoded hex will look wrong
  in one of the two themes.
- **Form text must stay at 16px.** Below that, iOS Safari zooms the viewport
  when a field is focused, which reads as the page lurching sideways mid-typing.
- **Tap targets are 44px minimum.**
- **Screenshots on the welcome page live in `web/screenshots/`**, one set per
  language (`<screen>-<lang>.webp`), embedded like every other asset. There is
  no image tooling in the sandbox; `.claude/skills/verify-ui/welcome-shots.js`
  seeds a demo family, captures and re-encodes them through Chromium.
- **Any fixed-size icon container must set `overflow: hidden`.** Material
  Symbols render as ligature text, so until the font loads (or if it never
  does) each glyph is its literal name — `dishwasher_gen` etc. — which will
  overflow its box and intercept clicks meant for its neighbours.
- **The icon font is self-hosted on purpose** (`web/fonts/`, refreshed with
  `scripts/update-icon-font.sh`). Don't bring back Google Fonts or any other
  third-party request: the privacy policy promises none, and that is also
  why the app needs no cookie banner.
- **The icon font has one weight (400).** Weight is the expensive axis: a
  second one more than doubles the file. Mark state with `FILL` instead.
- **Icon glyphs stay hidden until the font is confirmed loaded.**
  `web/icon-probe.js`, a blocking script in `index.html`/`login.html`'s
  `<head>`, adds `icons-loading` to
  `<html>`, which `app.css` uses to `visibility: hidden` every
  `.material-symbols-outlined` glyph. Without it, a slow or missing font (just
  the ~460KB self-hosted font in `web/fonts/` not yet downloaded on first
  visit, or a request that failed) shows the raw ligature name the instant the HTML
  parses — worse than the overflow case above, since `overflow: hidden` alone
  just clips that text mid-word rather than hiding it.
- **Don't decide whether that font loaded with the Font Loading API.** When
  no `@font-face` for the family is registered (app.css not loaded yet, or a
  stale cached copy without it), an unregistered family counts as an
  available *system* font, so `document.fonts.load()` **resolves** and `document.fonts.check()`
  returns **true**. Both report success for exactly the case that most needs
  catching, and an earlier version of this script trusted them and revealed
  the raw names on a real phone. The script instead measures a probe span:
  with the font, `"settings"` is one ~24px glyph; without it the word runs
  60px+. It re-runs that check on `fonts.ready` and a 3s backstop, so a font
  arriving late still upgrades the page.
- **There are two failure states, not one.** `icons-loading` is the transient
  "don't know yet"; `icons-unavailable` is terminal, and is where a page whose
  font never arrives ends up. It clamps every glyph to a 1em
  box and draws a neutral placeholder, so icon-only controls stay visible and
  tappable instead of turning into blank gaps or overflowing words. Anything
  that adds a new icon context gets this for free; anything that hardcodes an
  icon's size in px should still expect the 1em box in that state.
- Respect `env(safe-area-inset-*)` on anything pinned to a screen edge.

## Pull requests

**A PR that changes anything visible includes screenshots of the change.**
Reviewers can't run the branch, and a UI diff is unreadable as text — a
screenshot is the only way the change is actually reviewable. Capture them
with the `verify-ui` skill, at phone width, and include:

- the screen you changed, before and after where the difference is subtle;
- both languages if you touched or added any user-facing string, since `nb`
  is the one that silently falls back;
- dark mode or a 320px screen when the change involves layout.

GitHub has no API for attaching an image to a PR body, so they go on a
throwaway orphan branch, embedded by raw URL — that keeps binaries out of
`main` and out of the PR's own diff. `.claude/skills/verify-ui/pr-shots.sh
<topic> <png>...` does the whole thing and prints the Markdown; say in the PR
that the `pr-assets/<topic>` branch can be deleted once merged.

## House style

Comments here explain *why*, not *what* — usually the constraint or the bug
that forced the code into its current shape. Match that: a comment restating
the code is noise, but the reason a value is what it is, is worth keeping.
