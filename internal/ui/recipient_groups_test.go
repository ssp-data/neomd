package ui

import (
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
