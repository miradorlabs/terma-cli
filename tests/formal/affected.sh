#!/usr/bin/env bash
# Maps changed repository paths to affected formal verification areas and Go property packages.
# Usage:
#   tests/formal/affected.sh <path> [<path>...]
#   tests/formal/affected.sh --git [<base-ref>]   # default base-ref: HEAD
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
root="$(cd "$here/../.." && pwd)"

if [ $# -eq 0 ] || [ "${1:-}" = "-h" ] || [ "${1:-}" = "--help" ]; then
  sed -n '2,5p' "$0" | sed 's/^# \{0,1\}//'
  exit 0
fi

files=()
if [ "$1" = "--git" ]; then
  base="${2:-HEAD}"
  while IFS= read -r f; do
    [ -n "$f" ] && files+=("$f")
  done < <(git -C "$root" diff --name-only "$base")
else
  files=("$@")
fi

[ ${#files[@]} -eq 0 ] && exit 0

python3 - "$here/areas.json" "${files[@]}" <<'EOF'
import fnmatch, json, sys

spec = json.load(open(sys.argv[1]))
changed = [p.lstrip("./") for p in sys.argv[2:]]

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
