# ToScreen Recipient Groups Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** Render the ToScreen folder as collapsible groups keyed by the recipient address (inquiries@, main, old addresses…), ordered by importance.

**Architecture:** A pure grouping module (`internal/ui/recipient_groups.go`) assigns each email a group key from To/CC and orders groups (config override → config order → alphabetical → `other`). `applyFilter` calls a grouped variant of `setEmails` when the active folder is ToScreen, inserting `groupHeaderItem` rows into the bubbles list; collapsed groups simply omit their email rows. `z` becomes a chord prefix (`za` toggles), unread-only moves to `Z`.

**Tech Stack:** Go 1.22, bubbletea v1.3.10, bubbles `list`, BurntSushi TOML config.

**Spec:** `docs/superpowers/specs/2026-12-08-toscreen-recipient-groups-design.md`

## Global Constraints

- Groups only in the ToScreen folder view (`m.activeFolder() == m.cfg.Folders.ToScreen`, `m.offTabFolder == ""`); no other folder, search, or off-tab view changes.
- Groups always start expanded; never auto-collapse. Collapsed state is session-only (not persisted), survives refresh/folder switch.
- Config override key: `[screener.groups] order = [...]`, wildcards `*@domain` / `@domain` match exactly like `alternative_emails`.
- Group key of unmatched-but-present recipient = that bare lowercased address; no recipient at all → `"other"`, always last.
- Header text: `▾ <key> (<count>)` expanded, `▸ <key> (<count>)` collapsed.
- `za` toggles the group under the cursor (header or email row). `Z` toggles unread-only (replaces plain `z`).
- No `Delivered-To` fetch. No changes to IMAP layer.
- Keep diffs minimal; keybindings only edited in `internal/ui/keys.go`; regenerate docs with `make build`.

## Review Focus

1. **Actions while cursor is on a header row** — `enter`, `I/O/F/P`, `x`/mark, `e`, `M…` must do nothing (not act on a neighbouring email). Relies on `selectedEmail()` returning nil for non-`emailItem`; Task 3 adds a test.
2. **Display names in To** — `e.To` is `"Name <addr>, addr2"` (from `formatEnvelopeAddr`); keys must be bare lowercased addresses. Task 2 test with display names and mixed case.
3. **Filters empty a group** — with `/` filter or `Z` unread-only, groups with zero remaining emails are omitted (no empty headers). Task 3 test.
4. **Cursor after screening** — after `I` moves the last email of a group out, the cursor must not land on a dangling header of a vanished group; existing post-move reselect (model.go ~1877–1940) must skip headers. Task 3 test that `restoreSelection` style lookups only match `emailItem`.
5. **Wildcard mine entry** — `*@ssp.sh` matched by `a@ssp.sh` and `b@ssp.sh` makes two groups at that pattern's rank, alphabetical between themselves. Task 2 test.

---

### Task 1: Config — override list + ordered "my addresses"

**Files:**
- Modify: `internal/config/config.go` (`ScreenerConfig` ~129; near `matchesAlternative` ~83)
- Test: `internal/config/config_test.go`

**Interfaces:**
- Produces:
  - `type ScreenerGroupsConfig struct { Order []string \`toml:"order"\` }`, field `Groups ScreenerGroupsConfig \`toml:"groups"\`` on `ScreenerConfig`.
  - `func MatchesAddrPattern(pattern, addr string) bool` — single-entry form of `matchesAlternative` (refactor `matchesAlternative` to loop over it; behaviour unchanged).
  - `func (c *Config) MyAddressPatterns() []string` — in order: each account's From bare address, then that account's `AlternativeEmails`; then each `[[senders]]` From bare address; then root `AlternativeEmails`. Lowercased, trimmed, deduplicated, empty dropped. Use legacy `c.Account` when `c.Accounts` is empty (mirror whatever existing accessor does that, e.g. the one used for account listing).

- [ ] **Step 1: Write failing tests**

```go
func TestMyAddressPatternsOrder(t *testing.T) {
	c := &Config{
		Accounts: []AccountConfig{
			{Name: "main", From: "Simon <Simon@Example.com>", AlternativeEmails: []string{"inquiries@example.com", "*@ssp.sh"}},
			{Name: "gmail", From: "simon@gmail.com"},
		},
		Senders:           []SenderConfig{{Name: "old", From: "Simon <old@hotmail.com>"}},
		AlternativeEmails: []string{"forward@x.io", "simon@example.com"},
	}
	want := []string{"simon@example.com", "inquiries@example.com", "*@ssp.sh", "simon@gmail.com", "old@hotmail.com", "forward@x.io"}
	// assert reflect.DeepEqual(c.MyAddressPatterns(), want)
}

func TestScreenerGroupsOrderParsed(t *testing.T) {
	// decode "[screener.groups]\norder = [\"a@x.com\", \"*@y.com\"]" via toml.Decode into Config
	// assert cfg.Screener.Groups.Order == []string{"a@x.com", "*@y.com"}
}

func TestMatchesAddrPattern(t *testing.T) {
	// ("*@ssp.sh","A@ssp.sh")=true, ("@ssp.sh","a@ssp.sh")=true,
	// ("*@ssp.sh","a@sub.ssp.sh")=false, ("x@y.com","X@Y.com")=true, ("","a@b.c")=false
}
```

- [ ] **Step 2:** `go test ./internal/config -run 'MyAddressPatterns|ScreenerGroups|MatchesAddrPattern'` → FAIL (undefined).
- [ ] **Step 3:** Implement the three items above. Parse From with `net/mail.ParseAddress`, falling back to the trimmed raw string on error.
- [ ] **Step 4:** Same command → PASS; `go test ./internal/config` → PASS (existing alternative tests unchanged).
- [ ] **Step 5:** Commit `feat(config): screener.groups order + ordered own-address patterns`.

---

### Task 2: Pure grouping + ordering

**Files:**
- Create: `internal/ui/recipient_groups.go`
- Test: `internal/ui/recipient_groups_test.go`

**Interfaces:**
- Consumes: `config.MatchesAddrPattern`, `(*config.Config).MyAddressPatterns()`, `cfg.Screener.Groups.Order`.
- Produces:
  - `const otherGroupKey = "other"`
  - `type recipientGroup struct { Key string; Emails []imap.Email }`
  - `func recipientGroupKey(e imap.Email, mine []string) string` — parse `e.To` then `e.CC` (`mail.ParseAddressList`, fallback: split on `,` and take text inside `<…>` or trimmed). First address (To before CC) matching any `mine` pattern → that bare lowercased address. Else first To address (bare, lowercased). Else first CC address. Else `otherGroupKey`.
  - `func groupEmails(emails []imap.Email, mine, override []string) []recipientGroup` — preserves the input order of emails inside each group; groups ordered by rank.

Ranking algorithm (not determined by signatures):

```
rank(key):
  if key == other → (3, 0, key)
  if i := first index in override where MatchesAddrPattern(override[i], key) → (0, i, key)
  if i := first index in mine     where MatchesAddrPattern(mine[i], key)     → (1, i, key)
  else → (2, 0, key)
sort groups by (tier, index, key) ascending
```

- [ ] **Step 1: Write failing tests**

```go
// helper: em(uid, to, cc string) imap.Email
func TestRecipientGroupKey(t *testing.T) {
	mine := []string{"simon@example.com", "inquiries@example.com", "*@ssp.sh"}
	// To "Acme <list@acme.com>, Inquiries <Inquiries@Example.com>" → "inquiries@example.com" (mine wins over earlier non-mine)
	// To "x@other.com", CC "simon@example.com"              → "simon@example.com"
	// To "Old <OLD@hotmail.com>"                             → "old@hotmail.com"
	// To "hi@ssp.sh"                                         → "hi@ssp.sh"
	// To "", CC ""                                           → "other"
	// To "undisclosed-recipients:;"                          → "other"
}

func TestGroupEmailsOrder(t *testing.T) {
	mine := []string{"simon@example.com", "inquiries@example.com", "*@ssp.sh", "simon@gmail.com"}
	emails := []imap.Email{
		em(1, "zeta@fwd.com", ""), em(2, "", ""), em(3, "simon@gmail.com", ""),
		em(4, "b@ssp.sh", ""), em(5, "a@ssp.sh", ""), em(6, "inquiries@example.com", ""),
		em(7, "alpha@fwd.com", ""), em(8, "simon@example.com", ""), em(9, "inquiries@example.com", ""),
	}
	// no override → keys: simon@example.com, inquiries@example.com, a@ssp.sh, b@ssp.sh,
	//                     simon@gmail.com, alpha@fwd.com, zeta@fwd.com, other
	// inquiries group UIDs == [6, 9] (input order kept)
	// override {"inquiries@example.com", "zeta@fwd.com"} →
	//   inquiries@example.com, zeta@fwd.com, simon@example.com, a@ssp.sh, b@ssp.sh,
	//   simon@gmail.com, alpha@fwd.com, other
}
```

- [ ] **Step 2:** `go test ./internal/ui -run 'RecipientGroupKey|GroupEmailsOrder'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS.
- [ ] **Step 5:** Commit `feat(ui): recipient grouping and ordering for ToScreen`.

---

### Task 3: Grouped list rendering + header rows

**Files:**
- Modify: `internal/ui/inbox.go` (`emailItem` ~19, `Render` ~56, after `setEmails` ~446)
- Modify: `internal/ui/model.go` (`Model` struct: add field; `applyFilter` ~4837–4886)
- Test: `internal/ui/recipient_groups_test.go`

**Interfaces:**
- Consumes: Task 2 `groupEmails`, `otherGroupKey`.
- Produces:
  - `type groupHeaderItem struct { key string; count int; collapsed bool }` implementing `list.Item` (`FilterValue() string { return "" }`).
  - `emailItem.group string` — group key of the row ("" outside grouped view).
  - `func setGroupedEmails(l *list.Model, groups []recipientGroup, collapsed map[string]bool, marked map[uint32]bool, spyPixels map[string]bool, sortField string, sortReverse bool, titleOf func(string) (string, bool)) tea.Cmd`
  - `Model.collapsedGroups map[string]bool` (lazily initialised; never cleared except by restart).
  - `func (m Model) groupedView() bool` — `len(m.folders) > 0 && m.offTabFolder == "" && !m.imapSearchResults && m.activeFolder() == m.cfg.Folders.ToScreen`.

Behaviour:
- `setGroupedEmails`: for each group, emit a header (count = `len(group.Emails)` after filtering); if not collapsed, run the existing per-group pipeline (`threadEmails` → `collapseMerges`) and emit `emailItem`s with `group` set. Factor the existing item-building loop body out of `setEmails` into a shared helper so both functions build `emailItem` identically; `index` counts email rows only, 1-based across all groups.
- `applyFilter`: after computing `filtered`, if `m.groupedView()` call `setGroupedEmails(..., groupEmails(filtered, m.cfg.MyAddressPatterns(), m.cfg.Screener.Groups.Order), m.collapsedGroups, ...)`; else unchanged `setEmails`. Groups with zero emails after filtering are never produced (groupEmails only creates groups from present emails).
- `Render`: if item is `groupHeaderItem`, render one line `▾ key (n)` / `▸ key (n)` using existing theme styles (bold primary; selected style when `index == m.Index()`), truncated to width. Otherwise unchanged.

- [ ] **Step 1: Write failing tests**

```go
func TestSetGroupedEmailsItems(t *testing.T) {
	// groups: inquiries@ (UIDs 6,9), other (UID 2); collapsed = {"other": true}
	// items: [header inquiries count2 !collapsed, email 6|9, email 9|6, header other count1 collapsed]
	// email rows have .group == "inquiries@example.com" and index 1,2
}

func TestGroupedHeaderSelectionIsNotAnEmail(t *testing.T) {
	// after setGroupedEmails, l.Select(0) (a header) → selectedEmail(l) == nil; selectedItem(l) ok == false
}

func TestApplyFilterGroupsOnlyInToScreen(t *testing.T) {
	// Model with cfg.Folders.ToScreen="ToScreen", folders containing it; active = ToScreen → first item is groupHeaderItem
	// active = Inbox → no groupHeaderItem in items
	// active = ToScreen with showUnreadOnly and all emails of one group Seen → that group's header absent
}

func TestGroupHeaderRender(t *testing.T) {
	// render header item via emailDelegate.Render into bytes.Buffer → contains "▾ inquiries@example.com (2)"; collapsed → "▸"
}
```

- [ ] **Step 2:** `go test ./internal/ui -run 'SetGroupedEmails|GroupedHeader|ApplyFilterGroups|GroupHeaderRender'` → FAIL.
- [ ] **Step 3:** Implement as above. Check the reselect loops at model.go ~1877 and ~1907 and the range at ~4463: they already type-assert `emailItem`, so headers are skipped — verify, do not change unless a header can be selected as a result; if the post-move cursor lands on a header whose group no longer exists it can't (header is gone), but if it lands on a header, leave it.
- [ ] **Step 4:** Same → PASS; `go test ./internal/ui` → PASS.
- [ ] **Step 5:** Commit `feat(ui): ToScreen grouped by recipient with header rows`.

---

### Task 4: Keys — `za` toggle, `Z` unread-only

**Files:**
- Modify: `internal/ui/model.go` (`case "z":` ~4521 → `pendingKey = "z"`; add `case "Z":` with old unread body; `handleChord` ~4889 add `case "z":`)
- Modify: `internal/ui/keys.go` (~170)
- Test: `internal/ui/recipient_groups_test.go`

**Interfaces:**
- Consumes: Task 3 `groupHeaderItem`, `emailItem.group`, `Model.collapsedGroups`, `groupedView()`.
- Produces: `func (m *Model) toggleSelectedGroup() tea.Cmd`.

Behaviour:
- `z` → `m.pendingKey = "z"`, status `"fold:  za toggle group  (esc to cancel)"`.
- chord `z` + `a`: if `!m.groupedView()` → status `"za: groups only in ToScreen"`, no-op. Else key = header's `key` or email row's `group`; flip `m.collapsedGroups[key]`; `applyFilter()`; then select the header row of that group (search items for `groupHeaderItem.key == key`). Any other second key → no-op.
- `Z` → body of old `z` handler; its status text `"Showing unread only · Z to show all"`.
- `keys.go`: replace `{"z", ...}` with `{"Z", "toggle unread-only view (zoomed out/zero inbox)"}` and add `{"za", "ToScreen: collapse/expand recipient group under cursor"}`. Grep the repo for other user-visible mentions of the `z` unread toggle (README, docs, status strings, welcome screen) and update them.

- [ ] **Step 1: Write failing tests**

```go
func TestZaTogglesGroupFromEmailRow(t *testing.T) {
	// grouped ToScreen model, cursor on an email of "inquiries@example.com"
	// send "z" then "a" via Update → collapsedGroups["inquiries@example.com"] == true,
	//   no emailItem with that group remains, selected item is its header (collapsed)
	// "z","a" again → expanded, emails back
}

func TestZaOutsideToScreenIsNoop(t *testing.T) { /* Inbox active: collapsedGroups empty, items unchanged */ }

func TestShiftZTogglesUnreadOnly(t *testing.T) {
	// "Z" → m.showUnreadOnly true; "Z" → false. Plain "z" alone → showUnreadOnly unchanged, pendingKey == "z"
}
```

- [ ] **Step 2:** `go test ./internal/ui -run 'Za|ShiftZ'` → FAIL.
- [ ] **Step 3:** Implement.
- [ ] **Step 4:** Same → PASS; `make test` → PASS; `make vet` clean.
- [ ] **Step 5:** `make build` (regenerates `docs/content/docs/keybindings.md`); commit `feat(ui): za toggles ToScreen group, unread-only moves to Z`.

---

### Task 5: Docs, invariants, changelog

**Files:**
- Modify: `docs/content/docs/screener.md` (add "Grouped by recipient" section with the `[screener.groups]` TOML example and the default-order rules from the spec)
- Modify: `README.md` only if it documents the `[screener]` config block or `z`; then `make docs` to sync
- Modify: `AGENTS.md` (`## Inbox Display` ~423: invariant "ToScreen is grouped by recipient; groups never auto-collapse; header rows are never acted on" with anchors `recipient_groups.go`, `setGroupedEmails`, tests from Tasks 2–4; `## Keybindings & Docs`: `z` is a fold prefix, unread-only is `Z`)
- Modify: `CHANGELOG.md` (`# 2026-12-08` heading, bold title, what/why/where, test names)

- [ ] **Step 1:** Write the doc edits above.
- [ ] **Step 2:** `make build && make test` → PASS, `git status` shows regenerated keybindings doc.
- [ ] **Step 3:** Manual check: `make demo`, `gk` to ToScreen, confirm headers, `za` collapse/expand, `Z` unread-only.
- [ ] **Step 4:** Commit `docs: ToScreen recipient groups`.
