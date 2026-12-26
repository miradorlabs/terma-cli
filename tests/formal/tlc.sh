# Shared TLC helpers for the tests/formal TLA+ areas. Source it; do not run it.
# Works with bash 3.2 (macOS) and Linux.
#   TLA2TOOLS        path to tla2tools.jar (default: downloaded once to the cache below)
#   JAVA             java binary (default: java)
#   TLC_XMX          TLC heap, e.g. 12g (default: 75% of this machine's RAM)

TLC_VERSION=1.7.4
TLC_JAR_URL="https://github.com/tlaplus/tlaplus/releases/download/v$TLC_VERSION/tla2tools.jar"
TLC_JAR_SHA=936a262061c914694dfd669a543be24573c45d5aa0ff20a8b96b23d01e050e88

sha256_of() {
  if command -v sha256sum >/dev/null 2>&1; then sha256sum "$1" | awk '{print $1}'
  else shasum -a 256 "$1" | awk '{print $1}'; fi
}

tlc_jar() {
  local jar=${TLA2TOOLS:-${XDG_CACHE_HOME:-$HOME/.cache}/tla/tla2tools-$TLC_VERSION.jar}
  if [ ! -f "$jar" ]; then
    mkdir -p "$(dirname "$jar")"
    curl -fsSL -o "$jar.tmp" "$TLC_JAR_URL" || { echo "could not download $TLC_JAR_URL" >&2; return 2; }
    mv "$jar.tmp" "$jar"
  fi
  if [ "$(sha256_of "$jar")" != "$TLC_JAR_SHA" ]; then
    echo "$jar is not tla2tools.jar v$TLC_VERSION (sha256 mismatch)" >&2
    return 2
  fi
  echo "$jar"
}

tlc_heap() {
  if [ -n "${TLC_XMX:-}" ]; then echo "-Xmx$TLC_XMX"; else echo "-XX:MaxRAMPercentage=75"; fi
}

# tlc <metadir> <cfg> <spec.tla> [extra TLC flags...]: runs TLC in the current directory.
# Caps the run at TLC_LIMIT seconds, else TLC_TIMEOUT (0 or unset: no cap), with GNU timeout,
# Homebrew gtimeout, or a watchdog that kills TLC when neither is installed.
tlc() {
  local meta=$1 cfg=$2 spec=$3 secs=${TLC_LIMIT:-${TLC_TIMEOUT:-0}} pid dog rc
  shift 3
  set -- -XX:+UseParallelGC "$(tlc_heap)" -cp "$TLC_JAR" tlc2.TLC \
    -workers auto -metadir "$meta" -config "$cfg" "$@" "$spec"
  # Generated safety breaks usually fail before the optimizing compiler pays off.
  # Temporal checks can still explore the whole graph before finding a violation.
  if [[ ${cfg##*/} == *+*.cfg ]] && grep -q '^INVARIANTS' "$cfg"; then
    set -- -XX:TieredStopAtLevel=1 "$@"
  fi
  set -- "${JAVA:-java}" "$@"
  if [ "$secs" = 0 ]; then "$@"; return; fi
  if command -v timeout >/dev/null 2>&1; then timeout "$secs" "$@"; return; fi
  if command -v gtimeout >/dev/null 2>&1; then gtimeout "$secs" "$@"; return; fi
  "$@" &
  pid=$!
  ( sleep "$secs"; kill "$pid" 2>/dev/null ) &
  dog=$!
  wait "$pid"
  rc=$?
  kill "$dog" 2>/dev/null
  wait "$dog" 2>/dev/null
  return $rc
}

TLC_JAR=$(tlc_jar) || exit 2
