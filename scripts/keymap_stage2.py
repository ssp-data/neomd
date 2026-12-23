#!/usr/bin/env python3
"""Stage-2 conversion helper for the neomd keymap refactor.

Reads internal/ui/keymap.go, derives act<ActionName> constants from the
registry, and rewrites the four main dispatch switches in model.go plus
handleChord to resolve through the Keymap. Case bodies are untouched —
only case labels change (key literals → action comparisons), so behavior
is preserved as long as the mapping is faithful.
"""
import re, sys

KEYMAP = "internal/ui/keymap.go"
MODEL = "internal/ui/model.go"

# ── derive the registry: (context, action) → [keys] ──────────────────
src = open(KEYMAP).read()
registry = {}  # action name → list of keys (last wins; all unique in-file)
for m in re.finditer(r'\{Ctx(\w+), "([a-z0-9_]+)", \[\]string\{([^}]*)\}', src):
    name = m.group(2)
    keys = re.findall(r'"([^"]*)"', m.group(3))
    registry[name] = keys

def camel(name):
    return "act" + "".join(p.capitalize() for p in name.split("_"))

consts = "\n".join(
    f'\t{camel(n)} = "{n}" // {registry[n][0] if registry[n] else "?"}'
    for n in sorted(registry)
)

# Insert the action-name constants after the Action type declaration.
anchor = "type Action struct {"
decl = (
    "// Action names — the stable identifiers the dispatch switches on.\n"
    "// The registry below and the [keys.<context>] TOML block both use them.\nconst (\n"
    + consts
    + "\n)\n\n"
)
if "// Action names" not in src:
    src = src.replace(anchor, decl + anchor, 1)
    open(KEYMAP, "w").write(src)
    print("keymap.go: constants inserted")
else:
    print("keymap.go: constants already present")
