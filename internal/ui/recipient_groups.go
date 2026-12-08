package ui

import (
	"net/mail"
	"sort"
	"strings"

	"github.com/sspaeti/neomd/internal/config"
	"github.com/sspaeti/neomd/internal/imap"
)

// otherGroupKey is the ToScreen group for mail with no usable recipient.
// It always sorts last.
const otherGroupKey = "other"

// recipientGroup is one ToScreen section: every email sent to Key.
type recipientGroup struct {
	Key    string
	Emails []imap.Email
}

// parseRecipients returns the bare, lowercased addresses of an address
// header ("Name <a@b>, c@d"). Entries without an "@" (group syntax such as
// "undisclosed-recipients:;") are dropped.
func parseRecipients(field string) []string {
	field = strings.TrimSpace(field)
	if field == "" {
		return nil
	}
	var raw []string
	if list, err := mail.ParseAddressList(field); err == nil {
		for _, a := range list {
			raw = append(raw, a.Address)
		}
	} else {
		for _, part := range strings.Split(field, ",") {
			part = strings.TrimSpace(part)
			if i := strings.LastIndex(part, "<"); i >= 0 {
				part = strings.TrimSuffix(part[i+1:], ">")
			}
			raw = append(raw, part)
		}
	}
	var out []string
	for _, a := range raw {
		a = strings.ToLower(strings.TrimSpace(a))
		if strings.Contains(a, "@") {
			out = append(out, a)
		}
	}
	return out
}

// recipientGroupKey picks the ToScreen group of e: the first To/CC address
// that is mine (matches a mine pattern), else the first To address, else the
// first CC address, else otherGroupKey.
func recipientGroupKey(e imap.Email, mine []string) string {
	to, cc := parseRecipients(e.To), parseRecipients(e.CC)
	for _, a := range append(append([]string{}, to...), cc...) {
		for _, p := range mine {
			if config.MatchesAddrPattern(p, a) {
				return a
			}
		}
	}
	if len(to) > 0 {
		return to[0]
	}
	if len(cc) > 0 {
		return cc[0]
	}
	return otherGroupKey
}

// groupEmails splits emails into recipient groups, keeping the input order
// inside each group. Groups are ordered by: the first matching override
// pattern ([screener.groups] order), then the first matching mine pattern
// (config order), then alphabetically, with otherGroupKey last. Several
// addresses matching the same pattern sort alphabetically among themselves.
func groupEmails(emails []imap.Email, mine, override []string) []recipientGroup {
	idx := map[string]int{}
	var groups []recipientGroup
	for _, e := range emails {
		k := recipientGroupKey(e, mine)
		i, ok := idx[k]
		if !ok {
			i = len(groups)
			idx[k] = i
			groups = append(groups, recipientGroup{Key: k})
		}
		groups[i].Emails = append(groups[i].Emails, e)
	}

	type rank struct{ tier, pos int }
	rankOf := func(k string) rank {
		if k == otherGroupKey {
			return rank{3, 0}
		}
		for i, p := range override {
			if config.MatchesAddrPattern(p, k) {
				return rank{0, i}
			}
		}
		for i, p := range mine {
			if config.MatchesAddrPattern(p, k) {
				return rank{1, i}
			}
		}
		return rank{2, 0}
	}
	sort.SliceStable(groups, func(i, j int) bool {
		a, b := rankOf(groups[i].Key), rankOf(groups[j].Key)
		if a.tier != b.tier {
			return a.tier < b.tier
		}
		if a.pos != b.pos {
			return a.pos < b.pos
		}
		return groups[i].Key < groups[j].Key
	})
	return groups
}
