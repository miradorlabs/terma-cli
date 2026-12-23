package e2e

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/e2e/configschema"
)

type BinaryFacts struct {
	Form             string               `json:"form"`
	Runtime          string               `json:"runtime,omitempty"`
	NodeCompat       string               `json:"node_compat,omitempty"`
	Engines          string               `json:"engines,omitempty"`
	RustcCommit      string               `json:"rustc_commit,omitempty"`
	SDK              map[string]string    `json:"sdk,omitempty"`
	SizeBytes        int64                `json:"size_bytes"`
	SHA256           string               `json:"sha256"`
	EnvVars          []string             `json:"env_vars,omitempty"`
	EnvVarsUncertain []string             `json:"env_vars_uncertain,omitempty"`
	EnvSource        string               `json:"env_source,omitempty"`
	SettingsKeys     []string             `json:"settings_keys,omitempty"`
	Settings         configschema.Options `json:"settings,omitempty"`
	InternalFlags    []string             `json:"internal_flags,omitempty"`
	FlagStems        string               `json:"internal_flag_stems,omitempty"`
	Models           []string             `json:"models,omitempty"`
	Heuristic        []string             `json:"heuristic,omitempty"`
}

func agentOf(harness string) string {
	if agent, ok := strings.CutSuffix(harness, "-desktop"); ok {
		return agent
	}
	return harness
}

var envPrefixes = map[string][]string{
	"claude":      {"ANTHROPIC_", "CLAUDE_", "DISABLE_", "ENABLE_", "MCP_", "OTEL_", "BASH_"},
	"codex":       {"CODEX_", "OPENAI_", "OTEL_", "AZURE_"},
	"antigravity": {"AGY_", "ANTIGRAVITY_", "GEMINI_", "GOOGLE_", "OTEL_"},
	"opencode":    {"OPENCODE_", "OTEL_"},
	"pi":          {"PI_"},
	"omp":         {"OMP_", "PI_", "OTEL_"},
	"grok":        {"GROK_", "XAI_", "OTEL_"},
	"hermes":      {"HERMES_", "OPENAI_", "OPENROUTER_", "ANTHROPIC_"},
	"dsh":         {"DSH_", "DEEPSEEK_", "OTEL_"},
	"copilot":     {"COPILOT_", "GH_", "GITHUB_", "OTEL_"},
}

var sdkPackages = []string{"@anthropic-ai/sdk", "@anthropic-ai/claude-agent-sdk", "openai", "@openai/agents", "@google/genai",
	"@modelcontextprotocol/sdk", "ai", "@ai-sdk/provider", "@opentelemetry/api", "@opentelemetry/sdk-node",
	"@github/copilot-sdk", "anthropic", "httpx", "litellm", "mcp", "opentelemetry-api", "pydantic"}

var rustCrates = []string{"tokio", "reqwest", "rustls", "hyper", "h2", "tonic", "rmcp", "opentelemetry", "opentelemetry_sdk",
	"opentelemetry-otlp", "sqlx-core", "tokio-tungstenite", "eventsource-stream"}

func RecordBinaryFacts(t *testing.T, b Binary) {
	t.Helper()
	facts, err := BinaryFactsOf(b)
	if err != nil {
		t.Logf("binary facts of %s %s: %v", b.Harness, b.Version, err)
		return
	}
	RecordBinary(t, b, facts)
}

func BinaryFactsOf(b Binary) (BinaryFacts, error) {
	path, err := filepath.EvalSymlinks(b.Path)
	if err != nil {
		return BinaryFacts{}, err
	}
	if native := npmPlatformBinary(path); native != "" {
		path = native
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return BinaryFacts{}, err
	}
	sum := sha256.Sum256(data)
	facts := BinaryFacts{Form: "executable", SizeBytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}
	corpus := data
	if bytes.HasPrefix(data, []byte("#!")) {
		facts.Form = "package"
		corpus = facts.readPackage(path, data)
	} else {
		facts.readExecutable(data)
	}
	harness := agentOf(b.Harness)
	facts.EnvVars, facts.EnvVarsUncertain = EnvVarsIn(corpus, envPrefixes[harness])
	facts.readSettings(harness, path, corpus)
	if len(facts.EnvVars) > 0 {
		facts.Heuristic = append(facts.Heuristic, "env_vars")
	}
	if harness == "claude" {
		if keys := SettingsKeysIn(corpus, "cleanupPeriodDays"); len(keys) > 0 {
			facts.SettingsKeys = keys
			facts.Heuristic = append(facts.Heuristic, "settings_keys")
		}
	}
	facts.InternalFlags, facts.FlagStems = InternalFlagsOf(harness, corpus)
	if len(facts.Settings) > 0 {
		facts.Heuristic = append(facts.Heuristic, "settings")
	}
	if facts.Models = ModelsIn(corpus, harness); len(facts.Models) > 0 {
		facts.Heuristic = append(facts.Heuristic, "models")
	}
	return facts, nil
}

var modelPatterns = map[string]*regexp.Regexp{
	"claude": regexp.MustCompile(`(claude-[a-z]+(?:(?:-\d+)+|-preview))`),
	"codex":  regexp.MustCompile(`"slug":\s*"([a-z0-9][a-z0-9.-]*)"`),
}

var claudeModelRE = regexp.MustCompile(`^claude-[a-z]+-(\d{1,2}(-\d{1,2})?(-\d{8})?|preview)$`)

func ModelsIn(data []byte, harness string) []string {
	re := modelPatterns[harness]
	if re == nil {
		return nil
	}
	ids := map[string]bool{}
	for _, m := range re.FindAllSubmatch(data, -1) {
		id := string(m[1])
		if harness == "claude" && (!claudeModelRE.MatchString(id) || strings.HasPrefix(id, "claude-desktop-") || strings.HasPrefix(id, "claude-code-")) {
			continue
		}
		ids[id] = true
	}
	return slices.Sorted(maps.Keys(ids))
}

func (f *BinaryFacts) readSettings(harness, path string, corpus []byte) {
	var js []byte
	switch harness {
	case "claude":
		js = corpus
		f.Settings = ClaudeSettingsIn(js)
	case "copilot":
		script, err := seaScript(path)
		if err != nil {
			return
		}
		js = script
		f.Settings = CopilotSettingsIn(js)
	default:
		return
	}
	if names := JSEnvReadsIn(js, envPrefixes[harness]); len(names) > 0 {
		f.EnvVars, f.EnvVarsUncertain, f.EnvSource = names, nil, "reads"
	}
}

var (
	bunUARE       = regexp.MustCompile(`bun/(\d+\.\d+\.\d+) npm/\S* node/(v\d+\.\d+\.\d+)`)
	bunRE         = regexp.MustCompile(`Bun v(\d+\.\d+\.\d+)`)
	rustcRE       = regexp.MustCompile(`/rustc/([0-9a-f]{40})/`)
	nodeReleaseRE = regexp.MustCompile(`nodejs\.org/download/release/(v\d+\.\d+\.\d+)/node-`)
	crateRE       = regexp.MustCompile(`/([a-z0-9_-]+)-(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)/src/`)
	jsSDKRE       = regexp.MustCompile("getUserAgent\\(\\)\\{return`([A-Za-z]+)/JS \\$\\{([\\w$]+)\\}`")
	semverLit     = `="(\d+\.\d+\.\d+(?:-[0-9A-Za-z.]+)?)"`
)

var jsSDKNames = map[string]string{"Anthropic": "@anthropic-ai/sdk", "OpenAI": "openai"}

func (f *BinaryFacts) readExecutable(data []byte) {
	if m := bunUARE.FindSubmatch(data); m != nil {
		f.Runtime, f.NodeCompat = "bun "+string(m[1]), string(m[2])
	} else if m := bunRE.FindSubmatch(data); m != nil {
		f.Runtime = "bun " + string(m[1])
	} else if commit := mostCommon(rustcRE, data, 1); commit != "" {
		f.Runtime, f.RustcCommit = "rust", commit
	} else if m := nodeReleaseRE.FindSubmatch(data); m != nil {
		f.Runtime = "node " + string(m[1])
		if bytes.Contains(data, []byte("NODE_SEA_FUSE_")) {
			f.Runtime += " (single executable application)"
		}
	}
	if f.Runtime != "" {
		f.Heuristic = append(f.Heuristic, "runtime")
	}
	sdk := JSSDKsIn(data)
	if f.Runtime == "rust" {
		sdk = RustCratesIn(data)
	}
	if len(sdk) > 0 {
		f.SDK = sdk
		f.Heuristic = append(f.Heuristic, "sdk")
	}
}

func JSSDKsIn(data []byte) map[string]string {
	out := map[string]string{}
	for _, m := range jsSDKRE.FindAllSubmatch(data, -1) {
		pkg := jsSDKNames[string(m[1])]
		if _, done := out[pkg]; done || pkg == "" {
			continue
		}
		re := regexp.MustCompile(`[^\w$]` + regexp.QuoteMeta(string(m[2])) + semverLit)
		if v := re.FindSubmatch(data); v != nil {
			out[pkg] = string(v[1])
		}
	}
	return out
}

func RustCratesIn(data []byte) map[string]string {
	counts := map[[2]string]int{}
	for _, m := range crateRE.FindAllSubmatch(data, -1) {
		counts[[2]string{string(m[1]), string(m[2])}]++
	}
	out := map[string]string{}
	best := map[string]int{}
	for k, n := range counts {
		if slices.Contains(rustCrates, k[0]) && n > best[k[0]] {
			out[k[0]], best[k[0]] = k[1], n
		}
	}
	return out
}

func mostCommon(re *regexp.Regexp, data []byte, group int) string {
	counts := map[string]int{}
	for _, m := range re.FindAllSubmatch(data, -1) {
		counts[string(m[group])]++
	}
	best, n := "", 0
	for k, c := range counts {
		if c > n || (c == n && k < best) {
			best, n = k, c
		}
	}
	return best
}

func (f *BinaryFacts) readPackage(script string, head []byte) []byte {
	for range 3 {
		shebang, _, _ := bytes.Cut(head, []byte("\n"))
		next := shellForwardRE.FindSubmatch(head)
		if next == nil || !bytes.Contains(shebang, []byte("sh")) || string(next[1]) == script {
			break
		}
		data, err := os.ReadFile(string(next[1]))
		if err != nil || !bytes.HasPrefix(data, []byte("#!")) {
			break
		}
		script, head = string(next[1]), data
	}
	shebang, _, _ := bytes.Cut(head, []byte("\n"))
	if bytes.Contains(shebang, []byte("python")) {
		return f.readPythonPackage(string(bytes.Fields(shebang[2:])[0]), filepath.Dir(script))
	}
	if m := pythonLauncherRE.FindSubmatch(head); m != nil {
		return f.readPythonPackage(string(m[1]), filepath.Dir(string(m[2])))
	}
	if m := pythonBootstrapRE.FindSubmatch(head); m != nil {
		if root := pythonBootstrapRootRE.FindSubmatch(head); root != nil {
			return f.readPythonPackage(string(m[1]), string(root[1]))
		}
	}
	f.Runtime = "node"
	root := filepath.Dir(script)
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		if fileExists(filepath.Join(dir, "package.json")) {
			root = dir
			break
		}
	}
	var pkg struct {
		Engines map[string]string `json:"engines"`
	}
	if data, err := os.ReadFile(filepath.Join(root, "package.json")); err == nil {
		_ = json.Unmarshal(data, &pkg)
		f.Engines = pkg.Engines["node"]
	}
	f.SDK = map[string]string{}
	for _, name := range sdkPackages {
		if v := installedVersion(root, name); v != "" {
			f.SDK[name] = v
		}
	}
	maps.Copy(f.SDK, JSSDKsIn(sourceOf(root, []string{".js", ".mjs", ".cjs"}, true)))
	if len(f.SDK) == 0 {
		f.SDK = nil
	}
	f.SizeBytes = dirSize(root)
	return sourceOf(root, []string{".js", ".mjs", ".cjs"}, false)
}

var pythonLauncherRE = regexp.MustCompile(`exec\s+"([^"]*/bin/python[0-9.]*)"\s+"([^"]+)"`)

var (
	pythonBootstrapRE     = regexp.MustCompile(`(?m)^exec\s+'?(/[^'\s]*/python[0-9.]*)'?\s+-I\s+-c\s`)
	pythonBootstrapRootRE = regexp.MustCompile(`sys\.path\.insert\(0,\s*(?:'"'"'|'|")(/[^'"]+)`)
	shellForwardRE        = regexp.MustCompile(`(?m)^exec\s+'?(/[^'\s]+)'?\s+"\$@"\s*$`)
)

func (f *BinaryFacts) readPythonPackage(python, app string) []byte {
	venv := filepath.Dir(filepath.Dir(python))
	if cfg, err := os.ReadFile(filepath.Join(venv, "pyvenv.cfg")); err == nil {
		for line := range strings.Lines(string(cfg)) {
			k, v, _ := strings.Cut(line, "=")
			if k = strings.TrimSpace(k); k == "version" || k == "version_info" {
				f.Runtime = "python " + strings.TrimSpace(v)
				break
			}
		}
	}
	sites, _ := filepath.Glob(filepath.Join(venv, "lib", "python*", "site-packages"))
	if len(sites) == 0 {
		return nil
	}
	site := sites[0]
	if f.Runtime == "" {
		f.Runtime = "python " + strings.TrimPrefix(filepath.Base(filepath.Dir(site)), "python")
	}
	f.SDK = map[string]string{}
	infos, _ := filepath.Glob(filepath.Join(site, "*.dist-info"))
	for _, info := range infos {
		name, version, ok := strings.Cut(strings.TrimSuffix(filepath.Base(info), ".dist-info"), "-")
		if ok && slices.Contains(sdkPackages, strings.ToLower(strings.ReplaceAll(name, "_", "-"))) {
			f.SDK[strings.ToLower(strings.ReplaceAll(name, "_", "-"))] = version
		}
	}
	if len(f.SDK) == 0 {
		f.SDK = nil
	}
	f.SizeBytes = dirSize(venv)
	src := sourceOf(site, []string{".py"}, false)
	if !strings.HasPrefix(app, venv+string(filepath.Separator)) {
		f.SizeBytes = dirSize(app)
		src = sourceOfExcept(app, []string{".py"}, venv)
	}
	return src
}

func sourceOfExcept(root string, exts []string, skip string) []byte {
	var buf bytes.Buffer
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || buf.Len() > maxSource || (d.IsDir() && (path == skip || d.Name() == "node_modules")) {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() && slices.Contains(exts, filepath.Ext(path)) {
			if data, err := os.ReadFile(path); err == nil {
				buf.Write(data)
				buf.WriteByte('\n')
			}
		}
		return nil
	})
	return buf.Bytes()
}

func npmPlatformBinary(script string) string {
	dir := filepath.Dir(script)
	for ; dir != filepath.Dir(dir) && !fileExists(filepath.Join(dir, "package.json")); dir = filepath.Dir(dir) {
	}
	arch := map[string]string{"amd64": "x64"}[runtime.GOARCH]
	if arch == "" {
		arch = runtime.GOARCH
	}
	name := filepath.Base(dir)
	platform := filepath.Join(filepath.Dir(dir), name+"-"+runtime.GOOS+"-"+arch)
	for _, bin := range []string{name, filepath.Join("bin", name)} {
		if info, err := os.Stat(filepath.Join(platform, bin)); err == nil && info.Mode().IsRegular() && info.Mode()&0o111 != 0 {
			return filepath.Join(platform, bin)
		}
	}
	return ""
}

func installedVersion(root, name string) string {
	for dir := root; dir != filepath.Dir(dir); dir = filepath.Dir(dir) {
		data, err := os.ReadFile(filepath.Join(dir, "node_modules", name, "package.json"))
		if err != nil {
			continue
		}
		var pkg struct {
			Version string `json:"version"`
		}
		if json.Unmarshal(data, &pkg) == nil && pkg.Version != "" {
			return pkg.Version
		}
	}
	return ""
}

const maxSource = 512 << 20

func sourceOf(root string, exts []string, withDeps bool) []byte {
	var buf bytes.Buffer
	_ = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil || buf.Len() > maxSource {
			return filepath.SkipDir
		}
		if d.IsDir() && !withDeps && d.Name() == "node_modules" && path != root {
			return filepath.SkipDir
		}
		if d.Type().IsRegular() && slices.Contains(exts, filepath.Ext(path)) {
			if data, err := os.ReadFile(path); err == nil {
				buf.Write(data)
				buf.WriteByte('\n')
			}
		}
		return nil
	})
	return buf.Bytes()
}

func dirSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && d.Type().IsRegular() {
			if info, err := d.Info(); err == nil {
				n += info.Size()
			}
		}
		return nil
	})
	return n
}

func EnvVarsIn(data []byte, prefixes []string) (names, uncertain []string) {
	if len(prefixes) == 0 {
		return nil, nil
	}
	isName := func(c byte) bool { return c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' }
	markers := append(slices.Clone(envSplitMarkers), prefixes...)
	sure, unsure := map[string]bool{}, map[string]bool{}
	declared, accessed := map[string]bool{}, map[string]bool{}
	for _, prefix := range prefixes {
		p := []byte(prefix)
		for i := 0; ; {
			j := bytes.Index(data[i:], p)
			if j < 0 {
				break
			}
			start := i + j
			i = start + len(p)
			if start > 0 && isName(data[start-1]) && (len(prefix) < 5 || data[start-1] == '_') {
				continue
			}
			end := i
			for end < len(data) && isName(data[end]) {
				end++
			}
			name := string(data[start:end])
			cut := false
			for _, q := range markers {
				if len(q) < 5 && !slices.Contains(envSplitMarkers, q) {
					continue
				}
				for k := 1; k < len(name); {
					at := strings.Index(name[k:], q)
					if at < 0 {
						break
					}
					if name[k+at-1] != '_' {
						name, cut = name[:k+at], true
						break
					}
					k += at + 1
				}
			}
			if !plausibleEnvVar(name, prefix) || bashVariables[name] {
				continue
			}
			if !cut {
				switch {
				case envAccessed(data, start):
					accessed[name] = true
				case assigned(data, end) && (start == 0 || data[start-1] != '.'):
					declared[name] = true
				}
			}
			if !cut && end < len(data) && data[end] >= 'a' && data[end] <= 'z' {
				unsure[name] = true
			} else {
				sure[name] = true
			}
		}
	}
	extends := func(name string, set ...map[string]bool) bool {
		for cut := len(name) - 1; cut >= 4; cut-- {
			for _, s := range set {
				if name[cut] != '_' && s[name[:cut]] {
					return true
				}
			}
		}
		return false
	}
	for name := range declared {
		if !accessed[name] {
			delete(sure, name)
			delete(unsure, name)
		}
	}
	for name := range sure {
		if extends(name, sure) {
			delete(sure, name)
		}
	}
	for name := range unsure {
		if !sure[name] && !extends(name, sure, unsure) {
			uncertain = append(uncertain, name)
		}
	}
	sort.Strings(uncertain)
	return slices.Sorted(maps.Keys(sure)), uncertain
}

func envAccessed(data []byte, start int) bool {
	before := bytes.TrimRight(data[max(0, start-16):start], `"'`)
	for _, s := range []string{"env.", "env[", "environ[", "environ.get(", "getenv(", "getEnv(", "env.get("} {
		if bytes.HasSuffix(before, []byte(s)) {
			return true
		}
	}
	return false
}

func assigned(data []byte, end int) bool {
	i := end
	for i < len(data) && i < end+3 && (data[i] == '"' || data[i] == '\'' || data[i] == ']') {
		i++
	}
	for i < len(data) && data[i] == ' ' {
		i++
	}
	return i+1 < len(data) && data[i] == '=' && data[i+1] != '=' && data[i+1] != '>'
}

var envSplitMarkers = []string{"SSL_CERT_", "OLDPWD", "PWD", "GOOGLE_", "NODE_", "EXEC_", "HTTPS_", "HTTP_", "XDG_",
	"RUST_", "GIT_", "TMPDIR", "AWS_"}

var bashVariables = map[string]bool{"BASH_ALIASES": true, "BASH_ARGC": true, "BASH_ARGV": true, "BASH_ARGV0": true,
	"BASH_CMDS": true, "BASH_COMMAND": true, "BASH_COMPAT": true, "BASH_ENV": true, "BASH_EXECUTION_STRING": true,
	"BASH_LINENO": true, "BASH_LOADABLES_PATH": true, "BASH_MONOSECONDS": true, "BASH_REMATCH": true, "BASH_SOURCE": true,
	"BASH_SOURCE_PATH": true, "BASH_SUBSHELL": true, "BASH_TRAPSIG": true, "BASH_VERSINFO": true, "BASH_VERSION": true,
	"BASH_XTRACEFD": true}

func plausibleEnvVar(name, prefix string) bool {
	rest := strings.TrimPrefix(name, prefix)
	return len(rest) >= 2 && len(name) <= 64 && !strings.HasSuffix(name, "_") && !strings.Contains(name, "__") &&
		strings.ContainsAny(rest, "ABCDEFGHIJKLMNOPQRSTUVWXYZ")
}

func SettingsKeysIn(data []byte, anchor string) []string {
	at := bytes.Index(data, []byte(anchor+":()=>"))
	if at < 0 {
		return nil
	}
	const window, maxGap = 400_000, 8_000
	lo, hi := max(0, at-window), min(len(data), at+window)
	re := regexp.MustCompile(`[{,]([A-Za-z_$][\w$]*):\(\)=>`)
	locs := re.FindAllSubmatchIndex(data[lo:hi], -1)
	idx := -1
	for i, l := range locs {
		if lo+l[2] == at {
			idx = i
		}
	}
	if idx < 0 {
		return nil
	}
	first, last := idx, idx
	for first > 0 && locs[first][0]-locs[first-1][1] <= maxGap {
		first--
	}
	for last < len(locs)-1 && locs[last+1][0]-locs[last][1] <= maxGap {
		last++
	}
	seen := map[string]bool{}
	for _, l := range locs[first : last+1] {
		seen[string(data[lo+l[2]:lo+l[3]])] = true
	}
	return slices.Sorted(maps.Keys(seen))
}
