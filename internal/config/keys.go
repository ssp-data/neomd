package config

import (
	"fmt"
	"sort"
	"strings"

	"github.com/BurntSushi/toml"
)

// KeysConfig carries the user's `[keys.<context>]` overrides.
//
// Each context is a sub-table of action name → key bindings, where a
// binding is either a single key ("go_back = \"j\"") or a list of aliased
// keys ("open_email = [\"enter\", \"ç\"]"). An override REPLACES an
// action's default key list; it does not append. Validation (unknown
// action, a key claimed by two actions) happens against the UI registry
// at Keymap resolution (internal/ui/keymap.go), not here — this type only
// carries what the user wrote.
//
// The TOML decoder cannot type map values that may be scalar or list, so
// the tables are extracted with the same raw pass as [tags.<keyword>]
// (parseTagRules) and normalized here.
type KeysConfig struct {
	// Contexts maps a context name ("inbox", "reader", …) to an
	// action-name → binding-list map. Filled by Load(), not a TOML field.
	Contexts map[string]map[string][]string
}

// parseKeysConfig extracts the [keys.<context>] sub-tables from
// config.toml, normalizing every binding to a list. Contexts with no
// valid table entries are omitted; an entirely absent [keys] block
// yields a nil map (the UI then uses pure defaults).
func parseKeysConfig(path string) map[string]map[string][]string {
	raw := map[string]any{}
	if _, err := toml.DecodeFile(path, &raw); err != nil {
		return nil
	}
	keys, ok := raw["keys"].(map[string]any)
	if !ok {
		return nil
	}

	out := map[string]map[string][]string{}
	// Deterministic order for stable startup-error messages.
	ctxs := make([]string, 0, len(keys))
	for ctx := range keys {
		ctxs = append(ctxs, ctx)
	}
	sort.Strings(ctxs)

	for _, ctx := range ctxs {
		tbl, ok := keys[ctx].(map[string]any)
		if !ok {
			continue // not a table — the load-time validation reports it
		}
		for action, val := range tbl {
			bindings, err := normalizeBinding(val)
			if err != nil {
				// Malformed values are surfaced by the UI validation with
				// the context prefix; skip here so every error is reported
				// from one place.
				continue
			}
			if out[ctx] == nil {
				out[ctx] = map[string][]string{}
			}
			out[ctx][action] = bindings
		}
	}
	return out
}

// normalizeBinding accepts a single key ("j") or a list of keys
// (["enter", "ç"]) and returns the list form.
func normalizeBinding(val any) ([]string, error) {
	switch v := val.(type) {
	case string:
		if strings.TrimSpace(v) == "" {
			return nil, fmt.Errorf("empty binding")
		}
		return []string{v}, nil
	case []any:
		var out []string
		for _, item := range v {
			s, ok := item.(string)
			if !ok {
				return nil, fmt.Errorf("binding list contains a non-string entry")
			}
			if strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("binding list contains an empty entry")
			}
			out = append(out, s)
		}
		if len(out) == 0 {
			return nil, fmt.Errorf("empty binding list")
		}
		return out, nil
	default:
		return nil, fmt.Errorf("binding must be a key or a list of keys")
	}
}
