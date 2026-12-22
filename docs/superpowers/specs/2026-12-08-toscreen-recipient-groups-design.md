# ToScreen grouped by recipient address — design

Date: 2026-12-08 · Status: approved

## Intent

10+ addresses forward into one unified inbox on purpose. When screening, it
matters *which* address a mail was sent to (inquiries, main, an old address).
Opening ToScreen should show, in one view, what is most important right now —
grouped by recipient, most important group on top.

## Goals

- ToScreen list rendered as recipient groups with header rows: `▾ addr (count)`.
- Groups always start expanded; collapse only manually.
- Group order: explicit config override, else derived from config order, else
  alphabetical, `other` last.

## Non-goals / anti-goals

- No auto-collapse, ever. No collapsed state persisted across restarts.
- No named profiles (work/holiday was only the motivation).
- No live reordering of groups.
- No `Delivered-To` / `X-Original-To` fetch (extra header cost).
- No grouping in folders other than ToScreen.

## Approaches considered

- **A. Order derived from config** — chosen as the default.
- **B. Explicit order list in config** — chosen as an override of A
  (single list, not profiles).
- **C. Live move groups up/down** — rejected: not needed.

## Design

### Group assignment (per email)

1. Parse `To` + `CC` addresses.
2. First address that is "mine" (an account's From address, an account's
   `alternative_emails`, `[[senders]]` From, root `alternative_emails`) →
   group key = that address (lowercased). For wildcard entries
   (`*@domain`) the key is the concrete matched address.
3. Else first `To` address → its own group (unconfigured provider forward).
4. Else → `other`.

### Group order

1. If `[screener.groups] order = [...]` is set: groups matching entries come
   first, in list order (wildcards match like `alternative_emails`; several
   addresses matching one wildcard entry sort alphabetically among themselves).
2. Remaining configured addresses in config order: each account's From →
   that account's `alternative_emails` → `[[senders]]` → root
   `alternative_emails`.
3. Remaining addresses alphabetically.
4. `other` last.

```toml
[screener.groups]
order = ["inquiries@example.com", "simon@example.com", "*@ssp.sh"]
```

### Rendering & interaction

- Header row item type in the bubbles list: `▾ inquiries@example.com (3)` /
  `▸ … (2)` when collapsed. Collapsed groups omit their email rows.
- Within a group, existing sort + threading + merge-collapse apply unchanged.
- `j`/`k` traverse header rows too. Actions on a header row (open, screen,
  mark…) are no-ops or act on nothing — never on a hidden email.
- `za` on a header or on any email in a group toggles that group.
- Collapsed set is session state keyed by group address, survives refresh /
  folder switching, reset on restart.
- Unread-only toggle moves from `z` to `Z` (so `z` becomes a chord prefix).
  Edit `internal/ui/keys.go`; docs regenerate via `make build`.

## Left to the builder

- Exact header styling (reuse existing theme colours).
- How selection index / numbered jumps interact with header rows (keep email
  numbering counting emails only, if numbers are shown).
- Tests: group assignment, ordering (override, config order, alpha, other),
  collapse filtering, `za` chord, `Z` toggle. Update `AGENTS.md` and
  `CHANGELOG.md`.
