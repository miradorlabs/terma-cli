#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"

if [ $# -eq 0 ] || [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
  cat <<'EOF'
Maps changed repository paths to affected formal verification areas and Go property packages.
Usage:
  tests/formal/affected.sh <path> [<path>...]
  tests/formal/affected.sh --git [<base-ref>]   (default base-ref: HEAD)
EOF
  exit 0
fi

files=()
if [ "$1" = "--git" ]; then
  base="${2:-HEAD}"
  diff_out="$(git -C "$root" diff --no-renames --name-only "$base")"
  untracked_out="$(git -C "$root" ls-files --others --exclude-standard)"
  while IFS= read -r f; do
    [ -n "$f" ] && files+=("$f")
  done <<< "$diff_out"
  while IFS= read -r f; do
    [ -n "$f" ] && files+=("$f")
  done <<< "$untracked_out"
else
  files=("$@")
fi

[ ${#files[@]} -eq 0 ] && exit 0

python3 - "$here/areas.json" "${files[@]}" <<'EOF'
import fnmatch, json, os, sys

with open(sys.argv[1]) as fh:
    spec = json.load(fh)
changed = [os.path.normpath(p) for p in sys.argv[2:]]

tla = []
for area in spec["tla_areas"]:
    pats = area["files"] + [f"tests/formal/{area['name']}/*"]
    if any(fnmatch.fnmatch(c, pat) for c in changed for pat in pats):
        tla.append(area["name"])

props = []
for prop in spec["property_checks"]:
    if any(fnmatch.fnmatch(c, pat) for c in changed for pat in prop["files"]):
        props.append(prop["package"])

for a in tla:
    print(f"tla:{a}")
for p in props:
    print(f"property:{p}")
EOF
