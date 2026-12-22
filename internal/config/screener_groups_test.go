package config

import (
	"reflect"
	"testing"

	"github.com/BurntSushi/toml"
)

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
	if got := c.MyAddressPatterns(); !reflect.DeepEqual(got, want) {
		t.Fatalf("MyAddressPatterns() = %v, want %v", got, want)
	}
}

func TestScreenerGroupsOrderParsed(t *testing.T) {
	var cfg Config
	if _, err := toml.Decode("[screener.groups]\norder = [\"a@x.com\", \"*@y.com\"]\n", &cfg); err != nil {
		t.Fatal(err)
	}
	want := []string{"a@x.com", "*@y.com"}
	if !reflect.DeepEqual(cfg.Screener.Groups.Order, want) {
		t.Fatalf("Order = %v, want %v", cfg.Screener.Groups.Order, want)
	}
}

func TestMatchesAddrPattern(t *testing.T) {
	cases := []struct {
		pat, addr string
		want      bool
	}{
		{"*@ssp.sh", "A@ssp.sh", true},
		{"@ssp.sh", "a@ssp.sh", true},
		{"*@ssp.sh", "a@sub.ssp.sh", false},
		{"x@y.com", "X@Y.com", true},
		{"", "a@b.c", false},
	}
	for _, c := range cases {
		if got := MatchesAddrPattern(c.pat, c.addr); got != c.want {
			t.Errorf("MatchesAddrPattern(%q,%q) = %v, want %v", c.pat, c.addr, got, c.want)
		}
	}
}

func TestScreenerGroupsEnabledDefault(t *testing.T) {
	var cfg Config
	if !cfg.Screener.Groups.IsEnabled() {
		t.Fatal("grouping must be on when [screener.groups] enabled is unset")
	}
	if _, err := toml.Decode("[screener.groups]\nenabled = false\n", &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Screener.Groups.IsEnabled() {
		t.Fatal("enabled = false did not turn grouping off")
	}
}
