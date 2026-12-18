package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestNewBuilds(t *testing.T) {
	for _, tool := range []string{"bash", "curl", "jq", "go"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	now := time.Now().UTC()
	stamp := func(hours int) string { return now.Add(-time.Duration(hours) * time.Hour).Format(time.RFC3339Nano) }
	published := func(version string) map[string]any {
		return map[string]any{"version": version, "captured_at": stamp(48)}
	}
	whole := func(versions ...string) []map[string]any {
		var out []map[string]any
		for _, v := range versions {
			out = append(out, published(v))
		}
		return out
	}
	partial := func(version, attempted string) map[string]any {
		e := published(version)
		e["partial"] = true
		if attempted != "" {
			e["attempted_at"] = attempted
		}
		return e
	}
	withAttempts := func(e map[string]any, n int) map[string]any { e["attempts"] = n; return e }
	releases := []string{"1.0.0", "1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5", "1.1.0-beta.1"}
	afterFour := func(e map[string]any) []map[string]any { return append(whole("1.0.1", "1.0.2", "1.0.3", "1.0.4"), e) }
	for _, c := range []struct {
		name       string
		harness    string
		index      []map[string]any
		down       bool
		broken     bool
		env        []string
		extra      []string
		builds     map[string]string
		pkgs       map[string][]string
		ghReleases []map[string]any
		ghPages    [][]map[string]any
		want       string
	}{
		{name: "never published: the newest release alone", want: "claude=1.0.5"},
		{name: "the newest five not published, a late backport among them",
			index: whole("1.0.0", "1.0.1", "1.0.3", "1.0.5"), want: "claude=1.0.2,1.0.4"},
		{name: "every release published", index: whole("1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5")},
		{name: "a complete profile still missing checks is retried",
			index: afterFour(map[string]any{"version": "1.0.5", "attempted_at": stamp(7), "needs_checks": true}), want: "claude=1.0.5"},
		{name: "a profile missing checks stops at the same retry limit",
			index: afterFour(map[string]any{"version": "1.0.5", "attempted_at": stamp(7), "needs_checks": true, "attempts": 4})},
		{name: "a partial newest, attempted long ago, is tried again",
			index: afterFour(partial("1.0.5", stamp(7))), want: "claude=1.0.5"},
		{name: "a partial newest, attempted lately, waits though captured long ago",
			index: afterFour(partial("1.0.5", stamp(1)))},
		{name: "a partial newest from before attempted_at waits from its capture",
			index: afterFour(partial("1.0.5", "")), want: "claude=1.0.5"},
		{name: "a partial build among the newest five is tried again too",
			index: append(whole("1.0.1", "1.0.2", "1.0.3", "1.0.5"), partial("1.0.4", stamp(7))), want: "claude=1.0.4"},
		{name: "a partial build older than the newest five stays as it is",
			index: append(whole("1.0.1", "1.0.2", "1.0.3", "1.0.4", "1.0.5"), partial("1.0.0", stamp(7)))},
		{name: "an attempt stamped with an offset is read as the time it is",
			index: afterFour(partial("1.0.5", now.Add(-time.Hour).Format("2006-01-02T15:04:05.000+00:00")))},
		{name: "a partial build that has used its attempts stays as it is",
			index: afterFour(withAttempts(partial("1.0.5", stamp(7)), 4))},
		{name: "a partial build with attempts to spare is tried again",
			index: afterFour(withAttempts(partial("1.0.5", stamp(7)), 3)), want: "claude=1.0.5"},
		{name: "a page from before attempts were counted made one",
			index: afterFour(partial("1.0.5", stamp(7))), env: []string{"TERMA_REFERENCE_MAX_ATTEMPTS=1"}},
		{name: "an attempt time that does not parse is an old one",
			index: afterFour(partial("1.0.5", "yesterday")), want: "claude=1.0.5"},
		{name: "a reference that cannot be read is no build to capture", down: true},
		{name: "a reference that does not parse stops the run", broken: true},
		{name: "a github harness's reference that does not parse stops the run", harness: "antigravity", broken: true},
		{name: "a desktop app never published: its feed's newest", harness: "claude-desktop", want: "claude-desktop=1.2.0"},
		{name: "a desktop app's newest published", harness: "claude-desktop", index: whole("1.2.0")},
		{name: "a desktop app's partial newest, attempted long ago", harness: "claude-desktop",
			index: []map[string]any{partial("1.2.0", stamp(7))}, want: "claude-desktop=1.2.0"},
		{name: "a release whose Mac build is not on the registry yet waits", index: afterFour(published("1.0.4")),
			builds: platformBuilds("1.0.5"), pkgs: map[string][]string{macBuild: {"1.0.4"}, linuxBuild: {"1.0.5"}}},
		{name: "a release whose capture platforms' builds are out is captured", index: whole("1.0.1", "1.0.2", "1.0.3", "1.0.4"),
			builds: platformBuilds("1.0.5"), pkgs: map[string][]string{macBuild: {"1.0.5"}, linuxBuild: {"1.0.5"}}, want: "claude=1.0.5"},
		{name: "a platform build's registry that cannot be read waits", index: whole("1.0.1", "1.0.2", "1.0.3", "1.0.4"),
			builds: platformBuilds("1.0.5"), pkgs: map[string][]string{linuxBuild: {"1.0.5"}}},
		{name: "a release whose aliased Linux build is not out waits", index: whole("1.0.1", "1.0.2", "1.0.3", "1.0.4"),
			extra: []string{"1.0.5-darwin-arm64"}, builds: aliasedBuilds("1.0.5")},
		{name: "a release whose aliased builds are out is captured", index: whole("1.0.1", "1.0.2", "1.0.3", "1.0.4"),
			extra: []string{"1.0.5-darwin-arm64", "1.0.5-linux-x64"}, builds: aliasedBuilds("1.0.5"), want: "claude=1.0.5"},
		{name: "a waiting release does not hold back an older one", index: whole("1.0.1", "1.0.2", "1.0.4"),
			builds: platformBuilds("1.0.5"), pkgs: map[string][]string{macBuild: {"1.0.3"}, linuxBuild: {"1.0.3"}}, want: "claude=1.0.3"},
		{name: "github release never published: newest non-draft non-prerelease", harness: "antigravity", want: "antigravity=1.6.0"},
		{name: "github release missing a platform asset waits without holding back older", harness: "antigravity",
			index: whole("1.5.31"),
			ghReleases: []map[string]any{
				ghRelease("1.6.1", false, false, "agy_cli_mac_arm64.tar.gz"),
				ghRelease("1.6.0", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
				ghRelease("1.5.31", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
			}, want: "antigravity=1.6.0"},
		{name: "github release partial newest is retried and v-prefix stripped", harness: "antigravity",
			index: []map[string]any{published("1.5.31"), partial("1.6.0", stamp(7))},
			ghReleases: []map[string]any{
				ghRelease("v1.6.0", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
			}, want: "antigravity=1.6.0"},
		{name: "github release follows Link next pagination", harness: "antigravity",
			ghPages: [][]map[string]any{
				{ghRelease("1.7.0", true, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz")},
				{ghRelease("1.6.0", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz")},
			}, want: "antigravity=1.6.0"},
		{name: "github release unknown capture platform waits", harness: "antigravity",
			env: []string{"TERMA_REFERENCE_PLATFORMS=darwin-arm64 plan9-386"}, want: ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			harness := c.harness
			if harness == "" {
				harness = "claude"
			}
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/registry/@anthropic-ai/claude-code":
					versions := map[string]any{}
					for _, v := range append(slices.Clone(releases), c.extra...) {
						versions[v] = map[string]any{}
					}
					if c.builds != nil {
						versions["1.0.5"] = map[string]any{"optionalDependencies": c.builds}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"versions": versions, "dist-tags": map[string]string{"latest": "1.0.5"}})
				case "/registry/" + macBuild, "/registry/" + linuxBuild:
					out, ok := c.pkgs[strings.TrimPrefix(r.URL.Path, "/registry/")]
					if !ok {
						http.Error(w, "down", http.StatusInternalServerError)
						return
					}
					versions := map[string]any{}
					for _, v := range out {
						versions[v] = map[string]any{}
					}
					_ = json.NewEncoder(w).Encode(map[string]any{"versions": versions})
				case "/github/repos/google-antigravity/antigravity-cli/releases":
					if len(c.ghPages) > 0 {
						page := 1
						if p := r.URL.Query().Get("page"); p != "" {
							n, err := strconv.Atoi(p)
							if err != nil || n < 1 || n > len(c.ghPages) {
								http.NotFound(w, r)
								return
							}
							page = n
						}
						if page < len(c.ghPages) {
							w.Header().Set("Link", fmt.Sprintf(`<http://%s%s?per_page=100&page=%d>; rel="next"`, r.Host, r.URL.Path, page+1))
						}
						_ = json.NewEncoder(w).Encode(c.ghPages[page-1])
						return
					}
					rels := c.ghReleases
					if rels == nil {
						rels = []map[string]any{
							ghRelease("1.7.0", true, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
							ghRelease("1.6.1-rc.1", false, true, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
							ghRelease("1.6.0", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
							ghRelease("1.5.32", false, false, "agy_cli_mac_arm64.tar.gz", "agy_cli_linux_x64.tar.gz"),
						}
					}
					_ = json.NewEncoder(w).Encode(rels)
				case "/feeds/claude-desktop":
					_ = json.NewEncoder(w).Encode(map[string]any{"releases": []any{
						map[string]any{"updateTo": map[string]string{"version": "1.1.0"}},
						map[string]any{"updateTo": map[string]string{"version": "1.2.0"}}}})
				case "/reference/" + harness + "/index.json":
					switch {
					case c.down:
						http.Error(w, "down", http.StatusInternalServerError)
					case c.broken:
						_, _ = w.Write([]byte(`{"versions":[`))
					case c.index == nil:
						http.NotFound(w, r)
					default:
						_ = json.NewEncoder(w).Encode(map[string]any{"versions": c.index})
					}
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			cmd := exec.Command("bash", "reference/new-builds.sh")
			cmd.Env = append(cmd.Environ(), "TERMA_REFERENCE_HARNESSES="+harness, "TERMA_NPM_REGISTRY="+srv.URL+"/registry",
				"TERMA_GITHUB_API="+srv.URL+"/github", "TERMA_REFERENCE_FEEDS_URL="+srv.URL+"/feeds", "TERMA_REFERENCE_URL="+srv.URL+"/reference")
			cmd.Env = append(cmd.Env, c.env...)
			out, err := cmd.Output()
			if c.broken {
				if err == nil {
					t.Fatalf("new-builds.sh read a broken index and went on: %s", out)
				}
				return
			}
			if err != nil {
				t.Fatalf("new-builds.sh: %v\n%s", err, out)
			}
			if got := strings.TrimSpace(string(out)); got != c.want {
				t.Errorf("new-builds.sh = %q, want %q", got, c.want)
			}
		})
	}
}

const (
	macBuild   = "@anthropic-ai/claude-code-darwin-arm64"
	linuxBuild = "@anthropic-ai/claude-code-linux-x64"
)

func platformBuilds(version string) map[string]string {
	return map[string]string{macBuild: version, linuxBuild: version, "@anthropic-ai/claude-code-win32-x64": version}
}

func aliasedBuilds(version string) map[string]string {
	out := map[string]string{}
	for _, p := range []string{"darwin-arm64", "linux-x64", "win32-x64"} {
		out["@anthropic-ai/claude-code-"+p] = "npm:@anthropic-ai/claude-code@" + version + "-" + p
	}
	return out
}

func ghRelease(tag string, draft, prerelease bool, assets ...string) map[string]any {
	list := make([]map[string]string, 0, len(assets))
	for _, name := range assets {
		list = append(list, map[string]string{"name": name})
	}
	return map[string]any{"tag_name": tag, "draft": draft, "prerelease": prerelease, "assets": list}
}

func TestCaptureArgs(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("no bash")
	}
	write := func(dir, file string, rows any) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		data, err := json.Marshal(rows)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, file), data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	capture := func(dir, h, v string) {
		profile := Profile{Harness: h, Version: v, Platform: "darwin/arm64"}
		agent := v
		if strings.HasSuffix(h, "-desktop") {
			agent = "2.1.347"
			if h == "codex-desktop" {
				agent = "0.178.0-alpha.5"
			}
			data, err := json.Marshal(DesktopFacts{Agent: AgentFacts{Version: agent}})
			if err != nil {
				t.Fatal(err)
			}
			profile.Binary = data
		}
		write(dir, "profiles.json", []Profile{profile})
		write(dir, "compat.json", []CompatRow{{Harness: h, Version: agent, Platform: "darwin/arm64"}})
	}
	for _, h := range []string{"t3", "claude-desktop", "codex-desktop"} {
		t.Run(h, func(t *testing.T) {
			dir := t.TempDir()
			capture(dir, h, "1.0")
			cmd := exec.Command("bash", "reference/capture-args.sh", dir)
			cmd.Env = append(cmd.Environ(), "BUILDS="+h+"=1.0,1.1", "CLAUDE_BUILDS=", "CODEX_BUILDS=")
			want := "-attempted\n" + h + "=1.0,1.1\n-unfinished\n" + h + "=1.1\n"
			if out, err := cmd.CombinedOutput(); err != nil || string(out) != want {
				t.Errorf("single flat capture: %q, %v, want %q", out, err, want)
			}
			for _, rows := range [][]CompatRow{
				{},
				{{Harness: h, Version: "2.1.346", Platform: "darwin/arm64"}},
				{{Harness: h, Version: "1.0", Platform: "linux/amd64"}},
			} {
				write(dir, "compat.json", rows)
				cmd = exec.Command("bash", "reference/capture-args.sh", dir)
				cmd.Env = append(cmd.Environ(), "BUILDS="+h+"=1.0", "CLAUDE_BUILDS=", "CODEX_BUILDS=")
				if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "-unfinished\n"+h+"=1.0\n") {
					t.Errorf("missing macOS result counted as complete for %+v: %q, %v", rows, out, err)
				}
			}
		})
	}
	runs := t.TempDir()
	capture(filepath.Join(runs, "capture-claude"), "claude", "2.1.1")
	capture(filepath.Join(runs, "capture-antigravity"), "antigravity", "1.6.0")
	capture(filepath.Join(runs, "profiles-claude-desktop-1.1.0"), "claude-desktop", "1.1.0")
	capture(filepath.Join(runs, "profiles-codex-desktop-26.1106.1"), "codex-desktop", "26.1106.1")
	write(filepath.Join(runs, "compat-linux"), "compat.json", []CompatRow{
		{Harness: "claude", Version: "2.1.1", Platform: "linux/amd64"},
		{Harness: "codex", Version: "0.199.0", Platform: "linux/amd64"},
	})
	cmd := exec.Command("bash", "reference/capture-args.sh", runs)
	cmd.Env = append(cmd.Environ(), "BUILDS=claude=2.1.1\nantigravity=1.6.0\ncodex=0.200.0\nclaude-desktop=1.1.0,1.2.0\ncodex-desktop=26.1106.1",
		"CLAUDE_BUILDS=2.1.1", "CODEX_BUILDS=0.200.0")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("capture-args.sh: %v\n%s", err, out)
	}
	got := strings.Split(strings.TrimSpace(string(out)), "\n")
	want := []string{
		"-attempted", "claude=2.1.1",
		"-attempted", "antigravity=1.6.0",
		"-attempted", "codex=0.200.0", "-unfinished", "codex=0.200.0",
		"-attempted", "claude-desktop=1.1.0,1.2.0", "-unfinished", "claude-desktop=1.2.0",
		"-attempted", "codex-desktop=26.1106.1",
		"-unfinished", "codex=0.200.0",
	}
	if !slices.Equal(got, want) {
		t.Errorf("capture-args.sh =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	cmd = exec.Command("bash", "reference/capture-args.sh", runs)
	if err := os.Remove(filepath.Join(runs, "profiles-claude-desktop-1.1.0", "compat.json")); err != nil {
		t.Fatal(err)
	}
	cmd.Env = append(cmd.Environ(), "BUILDS=claude-desktop=1.1.0")
	if out, err := cmd.Output(); err != nil || strings.TrimSpace(string(out)) != "-attempted\nclaude-desktop=1.1.0\n-unfinished\nclaude-desktop=1.1.0" {
		t.Errorf("a desktop job missing its check results: %q, %v", out, err)
	}
}

func TestCapturePlan(t *testing.T) {
	for _, tool := range []string{"bash", "jq"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("no %s", tool)
		}
	}
	out := filepath.Join(t.TempDir(), "outputs")
	cmd := exec.Command("bash", "reference/capture-plan.sh", out)
	cmd.Stdin = strings.NewReader("claude=2.1.1,2.1.2\nclaude-desktop=1.2.0\ncodex-desktop=26.1212.41730,26.1212.42035\nt3=0.1.9\n../etc=1\ncodex=0.2;rm\nantigravity=latest\ndsh=0.2.2,last1\n")
	taken, err := cmd.Output()
	if err != nil {
		t.Fatalf("capture-plan.sh: %v", err)
	}
	if got, want := strings.TrimSpace(string(taken)), "claude=2.1.1,2.1.2\nclaude-desktop=1.2.0\ncodex-desktop=26.1212.41730,26.1212.42035\nt3=0.1.9"; got != want {
		t.Errorf("taken:\n%s\nwant\n%s", got, want)
	}
	data, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	outputs := string(data)
	for _, want := range []string{
		"claude=2.1.1,2.1.2\n", "claude_desktop=1.2.0\n", "t3=0.1.9\n",
		`matrix={"include":[{"harness":"claude","versions":"2.1.1,2.1.2"},{"harness":"t3","versions":"0.1.9"}]}` + "\n",
		"builds<<EOF\nclaude=2.1.1,2.1.2\nclaude-desktop=1.2.0\ncodex-desktop=26.1212.41730,26.1212.42035\nt3=0.1.9\nEOF\n",
	} {
		if !strings.Contains(outputs, want) {
			t.Errorf("outputs lack %q:\n%s", want, outputs)
		}
	}
	_, desktop, _ := strings.Cut(outputs, "desktop_matrix=")
	line, _, _ := strings.Cut(desktop, "\n")
	type job struct{ Harness, Version, Tests string }
	var matrix struct{ Include []job }
	const codex = "^(TestCodexDesktopProfile|TestRelayCodexDesktop|TestRelayCodexDesktopResumedElsewhere)$"
	want := []job{
		{"claude-desktop", "1.2.0", "^(TestClaudeDesktopProfile|TestRelayClaudeDesktop)$"},
		{"codex-desktop", "26.1212.41730", codex},
		{"codex-desktop", "26.1212.42035", codex},
	}
	if err := json.Unmarshal([]byte(line), &matrix); err != nil || !slices.Equal(matrix.Include, want) {
		t.Errorf("expected a separate runner for each app build, got %q: %v", line, err)
	}
	if strings.Contains(outputs, "etc") || strings.Contains(outputs, "rm") || strings.Contains(outputs, "latest") || strings.Contains(outputs, "last1") {
		t.Errorf("an input that names no harness reached the outputs:\n%s", outputs)
	}

	cmd = exec.Command("bash", "reference/capture-plan.sh", out+"-none")
	cmd.Stdin = strings.NewReader("")
	if taken, err := cmd.Output(); err != nil || len(taken) > 0 {
		t.Errorf("no builds: %q, %v", taken, err)
	}
	if _, err := os.Stat(out + "-none"); !os.IsNotExist(err) {
		t.Errorf("no builds wrote outputs: %v", err)
	}
}
