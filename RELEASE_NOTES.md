## What has changed?

neomd 0.10.8 groups the ToScreen folder by the address a mail was sent to. If many of your addresses forward into one inbox, you now see whether a new sender wrote to your inquiries address, your main address or an old one, with the groups that matter most on top. The screener also stays correct when a second neomd window or a synced copy changes the lists. One key changed: the unread-only toggle moved from `z` to `Z`.

**Highlights**

- **ToScreen grouped by recipient** — each address gets its own section, such as `▾ inquiries@example.com (3)`. A mail joins the group of the first of your own addresses in `To`/`Cc` (account `from`, `alternative_emails`, `[[senders]]`, `*@domain` patterns). Addresses that only exist as a forward at your provider get their own group, and mail with no recipient goes to `other`.
- **Group order follows your config** — groups appear in the order your accounts and addresses are configured, then the remaining addresses alphabetically, `other` last. List the groups you want on top with `[screener.groups] order = ["inquiries@example.com", "*@example.org"]`, or turn grouping off with `enabled = false`.
- **Fold groups with `za`** — as in vim, `za` on a group header or any mail in it collapses or expands that group, and `enter`/`l` on a header does the same. Groups start expanded and stay as you left them until you restart neomd. Screening keys and marks never act on header rows, and folding a group clears the marks of the mails it hides.
- **Breaking: unread-only is now `Z`** — `z` is the fold prefix for `za`. `esc`/`h` still leaves the unread-only view.

**Fixes**

- With two neomd windows open, or a list changed on another machine and synced (for example by Syncthing), auto-screen could move a sender you had just approved back to ToScreen, because the TUI read the screener lists only at startup. The lists are now reloaded whenever the files change, before every screener action and auto-screen.
- When a screener action failed halfway, the rollback rewrote every list file, dropping entries added by another instance along with comments and line order. It now reverts only the senders of the failed action.
- A list entry with an inline comment (`addr@example.com  # note`) could not be removed from the file, and appending to a hand-edited list without a final newline joined the new address onto the last line. Both work now.

See the Screener docs page, section "ToScreen is grouped by recipient address", for the config example.
