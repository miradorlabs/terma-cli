#!/bin/sh
exec python3 - "$0" "$@" <<'PY'
import argparse
import fnmatch
import json
import os
from pathlib import Path
import subprocess
import sys

script = Path(sys.argv[1]).resolve()
root = script.parents[2]
parser = argparse.ArgumentParser(prog=sys.argv[1], description="List formal checks for repository paths.")
parser.add_argument("--git", nargs="?", const="HEAD", metavar="BASE",
                    help="compare the working tree to BASE (default HEAD), including untracked files")
parser.add_argument("paths", nargs="*")
args = parser.parse_args(sys.argv[2:])


def git_paths(*command):
    result = subprocess.run(["git", *command], cwd=root, stdout=subprocess.PIPE)
    if result.returncode:
        sys.exit(result.returncode)
    return {os.fsdecode(p) for p in result.stdout.split(b"\0") if p}


if args.git is not None:
    if args.paths or args.git.startswith("-"):
        parser.error("--git accepts one base revision")
    changed = git_paths("diff", "--no-renames", "--name-only", "-z", args.git, "--")
    changed |= git_paths("ls-files", "--others", "--exclude-standard", "-z")
elif args.paths:
    changed = {os.path.normpath(p) for p in args.paths}
else:
    parser.print_help()
    sys.exit(0)


def touches(patterns):
    return any(fnmatch.fnmatchcase(path, pattern) for pattern in patterns for path in changed)


spec = json.loads(script.with_name("areas.json").read_text())
shared = touches(["tests/formal/run.sh", "tests/formal/tlc.sh"])
for area in spec["tla_areas"]:
    if shared or touches(area["files"] + [f"tests/formal/{area['name']}/*"]):
        print("tla:" + area["name"])
for check in spec["property_checks"]:
    directory = check["package"].removeprefix("./")
    if touches(check["files"] + [directory + "*_property_test.go", directory + "*_fuzz_test.go"]):
        print("property:" + check["package"])
PY
