package ui

import (
	"fmt"
	"testing"
)

func TestGroupMoves_BucketsBySrcDstInOrder(t *testing.T) {
	plan := []screenMove{
		{uid: 1, src: "INBOX", dst: "ToScreen"},
		{uid: 2, src: "INBOX", dst: "Feed"},
		{uid: 3, src: "INBOX", dst: "ToScreen"},
		{uid: 4, src: "INBOX", dst: "INBOX"}, // already there: dropped
		{uid: 5, src: "INBOX", dst: ""},      // no destination: dropped
		{uid: 6, src: "ToScreen", dst: "Feed"},
	}
	got := fmt.Sprint(groupMoves(plan))
	want := "[{INBOX ToScreen [1 3]} {INBOX Feed [2]} {ToScreen Feed [6]}]"
	if got != want {
		t.Errorf("groupMoves = %s, want %s", got, want)
	}
}

func TestReverseGroup_UsesReportedDestUIDsOnly(t *testing.T) {
	g := moveGroup{src: "ToScreen", dst: "INBOX", uids: []uint32{7, 8, 9}}
	u := reverseGroup(g, map[uint32]uint32{7: 100, 9: 102})
	if fmt.Sprint(u) != "{INBOX ToScreen [100 102]}" {
		t.Errorf("reverseGroup = %v", u)
	}
}
