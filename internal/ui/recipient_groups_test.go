package ui

import (
	"bytes"
	"strings"

	"github.com/sspaeti/neomd/internal/config"
	"reflect"
	"testing"

	"github.com/sspaeti/neomd/internal/imap"
)

func em(uid uint32, to, cc string) imap.Email {
	return imap.Email{UID: uid, To: to, CC: cc, Folder: "ToScreen", Subject: "s"}
}

func groupKeys(gs []recipientGroup) []string {
	out := make([]string, len(gs))
	for i, g := range gs {
		out[i] = g.Key
	}
	return out
}

func TestRecipientGroupKey(t *testing.T) {
	mine := []string{"simon@example.com", "inquiries@example.com", "*@ssp.sh"}
	cases := []struct {
		to, cc, want string
	}{
		{"Acme <list@acme.com>, Inquiries <Inquiries@Example.com>", "", "inquiries@example.com"},
		{"x@other.com", "simon@example.com", "simon@example.com"},
		{"Old <OLD@hotmail.com>", "", "old@hotmail.com"},
		{"hi@ssp.sh", "", "hi@ssp.sh"},
		{"", "", otherGroupKey},
		{"undisclosed-recipients:;", "", otherGroupKey},
	}
	for _, c := range cases {
		if got := recipientGroupKey(em(1, c.to, c.cc), mine); got != c.want {
			t.Errorf("recipientGroupKey(to=%q, cc=%q) = %q, want %q", c.to, c.cc, got, c.want)
		}
	}
}

func TestGroupEmailsOrder(t *testing.T) {
	mine := []string{"simon@example.com", "inquiries@example.com", "*@ssp.sh", "simon@gmail.com"}
	emails := []imap.Email{
		em(1, "zeta@fwd.com", ""), em(2, "", ""), em(3, "simon@gmail.com", ""),
		em(4, "b@ssp.sh", ""), em(5, "a@ssp.sh", ""), em(6, "inquiries@example.com", ""),
		em(7, "alpha@fwd.com", ""), em(8, "simon@example.com", ""), em(9, "inquiries@example.com", ""),
	}
	gs := groupEmails(emails, mine, nil)
	want := []string{"simon@example.com", "inquiries@example.com", "a@ssp.sh", "b@ssp.sh",
		"simon@gmail.com", "alpha@fwd.com", "zeta@fwd.com", otherGroupKey}
	if got := groupKeys(gs); !reflect.DeepEqual(got, want) {
		t.Fatalf("default order = %v, want %v", got, want)
	}
	if uids := []uint32{gs[1].Emails[0].UID, gs[1].Emails[1].UID}; !reflect.DeepEqual(uids, []uint32{6, 9}) || len(gs[1].Emails) != 2 {
		t.Fatalf("inquiries group UIDs = %v, want [6 9]", uids)
	}

	gs = groupEmails(emails, mine, []string{"inquiries@example.com", "zeta@fwd.com"})
	want = []string{"inquiries@example.com", "zeta@fwd.com", "simon@example.com", "a@ssp.sh", "b@ssp.sh",
		"simon@gmail.com", "alpha@fwd.com", otherGroupKey}
	if got := groupKeys(gs); !reflect.DeepEqual(got, want) {
		t.Fatalf("override order = %v, want %v", got, want)
	}
}

func groupedTestModel(active string) Model {
	cfg := &config.Config{
		Accounts: []config.AccountConfig{{Name: "main", From: "Simon <simon@example.com>", AlternativeEmails: []string{"inquiries@example.com"}}},
	}
	cfg.Folders.ToScreen = "ToScreen"
	cfg.Folders.Inbox = "INBOX"
	m := Model{cfg: cfg, width: 120, height: 40}
	m.folders = []string{"Inbox", "ToScreen"}
	if active == "ToScreen" {
		m.activeFolderI = 1
	}
	m.inbox = newInboxList(120, 30, "", "")
	m.markedUIDs = map[uint32]bool{}
	m.emails = []imap.Email{
		em(6, "inquiries@example.com", ""), em(9, "inquiries@example.com", ""), em(2, "", ""),
	}
	m.emails[2].Seen = true
	return m
}

func TestSetGroupedEmailsItems(t *testing.T) {
	l := newInboxList(120, 30, "", "")
	groups := []recipientGroup{
		{Key: "inquiries@example.com", Emails: []imap.Email{em(6, "inquiries@example.com", ""), em(9, "inquiries@example.com", "")}},
		{Key: otherGroupKey, Emails: []imap.Email{em(2, "", "")}},
	}
	setGroupedEmails(&l, groups, map[string]bool{otherGroupKey: true}, nil, nil, "date", true, nil)
	items := l.Items()
	if len(items) != 4 {
		t.Fatalf("got %d items, want 4: %#v", len(items), items)
	}
	h0, ok := items[0].(groupHeaderItem)
	if !ok || h0.key != "inquiries@example.com" || h0.count != 2 || h0.collapsed {
		t.Fatalf("item 0 = %#v, want expanded inquiries header count 2", items[0])
	}
	for i, want := range []int{1, 2} {
		e, ok := items[i+1].(emailItem)
		if !ok || e.group != "inquiries@example.com" || e.index != want {
			t.Fatalf("item %d = %#v, want email row in inquiries with index %d", i+1, items[i+1], want)
		}
	}
	h3, ok := items[3].(groupHeaderItem)
	if !ok || h3.key != otherGroupKey || h3.count != 1 || !h3.collapsed {
		t.Fatalf("item 3 = %#v, want collapsed other header count 1", items[3])
	}
}

func TestGroupedHeaderSelectionIsNotAnEmail(t *testing.T) {
	l := newInboxList(120, 30, "", "")
	setGroupedEmails(&l, []recipientGroup{{Key: "a@b.c", Emails: []imap.Email{em(1, "a@b.c", "")}}}, nil, nil, nil, "date", true, nil)
	l.Select(0)
	if e := selectedEmail(l); e != nil {
		t.Fatalf("selectedEmail on header = %#v, want nil", e)
	}
	if _, ok := selectedItem(l); ok {
		t.Fatal("selectedItem on header reported ok")
	}
}

func headerKeys(m Model) []string {
	var out []string
	for _, it := range m.inbox.Items() {
		if h, ok := it.(groupHeaderItem); ok {
			out = append(out, h.key)
		}
	}
	return out
}

func TestApplyFilterGroupsOnlyInToScreen(t *testing.T) {
	m := groupedTestModel("ToScreen")
	m.applyFilter()
	if got := headerKeys(m); !reflect.DeepEqual(got, []string{"inquiries@example.com", otherGroupKey}) {
		t.Fatalf("ToScreen headers = %v", got)
	}

	m = groupedTestModel("Inbox")
	m.applyFilter()
	if got := headerKeys(m); len(got) != 0 {
		t.Fatalf("Inbox has group headers %v", got)
	}

	m = groupedTestModel("ToScreen")
	m.showUnreadOnly = true // the only "other" email is Seen
	m.applyFilter()
	if got := headerKeys(m); !reflect.DeepEqual(got, []string{"inquiries@example.com"}) {
		t.Fatalf("unread-only headers = %v, want only inquiries", got)
	}
}

func TestGroupHeaderRender(t *testing.T) {
	l := newInboxList(120, 30, "", "")
	var buf bytes.Buffer
	emailDelegate{}.Render(&buf, l, 5, groupHeaderItem{key: "inquiries@example.com", count: 2})
	if !strings.Contains(buf.String(), "▾ inquiries@example.com (2)") {
		t.Fatalf("expanded header render = %q", buf.String())
	}
	buf.Reset()
	emailDelegate{}.Render(&buf, l, 5, groupHeaderItem{key: "other", count: 1, collapsed: true})
	if !strings.Contains(buf.String(), "▸ other (1)") {
		t.Fatalf("collapsed header render = %q", buf.String())
	}
}

// After the last email of a group is screened away, the cursor must land on
// an email row, never on a header (where the next I/O/F/P would do nothing).
func TestRemoveFromListSkipsGroupHeaders(t *testing.T) {
	m := groupedTestModel("ToScreen")
	m.emails = []imap.Email{em(6, "inquiries@example.com", ""), em(3, "simon@example.com", ""), em(4, "simon@example.com", "")}
	m.applyFilter()
	// items: [hdr simon, 3|4, 4|3, hdr inquiries, 6] — remove the last simon row
	var last imap.Email
	for i, it := range m.inbox.Items() {
		if e, ok := it.(emailItem); ok && e.group == "simon@example.com" {
			m.inbox.Select(i)
			last = e.email
		}
	}
	m.removeFromList([]imap.Email{last})
	e := selectedEmail(m.inbox)
	if e == nil || e.UID != 6 {
		t.Fatalf("cursor after removal on %#v, want email UID 6", m.inbox.SelectedItem())
	}
}
