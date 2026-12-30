package cli

import (
	"errors"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/doctor"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

func TestStatusLineVerdictInBothCommands(t *testing.T) {
	cases := []struct {
		name         string
		st           agents.StatusLineState
		err          error
		capture      doctor.StatusLineCapture
		doctorStatus doctor.Status
		doctorDetail string
		status       string
		readOnly     bool
		agent        string
		doctorFix    string
	}{
		{
			name: "settings unreadable", err: errors.New("permission denied"),
			capture:      doctor.StatusLineUnknown,
			doctorStatus: doctor.Warn, doctorDetail: "permission denied",
			status: "unknown (permission denied)",
		},
		{
			name:         "overridden by a repository's own settings",
			st:           agents.StatusLineState{Installed: true, Overrides: []string{".claude/settings.json"}},
			capture:      doctor.StatusLineOverridden,
			doctorStatus: doctor.Warn, doctorDetail: "overridden by .claude/settings.json; plan usage is not captured in this repository",
			status: "overridden here by .claude/settings.json — plan usage is not captured in this repository",
		},
		{
			name:         "capturing, the developer's renderer behind it",
			st:           agents.StatusLineState{Installed: true, Renderer: "~/bin/line.sh"},
			capture:      doctor.StatusLineBehind,
			doctorStatus: doctor.Pass, doctorDetail: "capturing plan usage, your own line still runs",
			status: "capturing plan usage; your own (~/bin/line.sh) runs behind it",
		},
		{
			name:         "capturing with terma's default line",
			st:           agents.StatusLineState{Installed: true},
			capture:      doctor.StatusLineDefault,
			doctorStatus: doctor.Pass, doctorDetail: "capturing plan usage (terma's default line)",
			status: "capturing plan usage (terma's default line)",
		},
		{
			name:         "replaced since terma wrapped it",
			st:           agents.StatusLineState{Replaced: true},
			capture:      doctor.StatusLineReplaced,
			doctorStatus: doctor.Warn, doctorDetail: "replaced by your own status line since terma wrapped it; plan usage is not captured",
			status: "replaced by your own since terma wrapped it — plan usage is NOT captured (run `terma setup`)", doctorFix: "terma setup",
		},
		{
			name:         "switched off",
			st:           agents.StatusLineState{Disabled: true},
			capture:      doctor.StatusLineSwitchedOff,
			doctorStatus: doctor.Warn, doctorDetail: `switched off ("enabled": false); plan usage is not captured`,
			status: "switched off (\"enabled\": false) — plan usage is NOT captured (run `terma setup`)", doctorFix: "terma setup",
		},
		{
			name:         "never wrapped",
			capture:      doctor.StatusLineNotWrapped,
			doctorStatus: doctor.Warn, doctorDetail: "not wrapped; plan usage is not captured",
			status: "not wrapped — plan usage is NOT captured (run `terma setup`)", doctorFix: "terma setup",
		},
		{
			name:     "never wrapped, read-only, printable",
			st:       agents.StatusLineState{ConfigPath: "/cfg/settings.json"},
			readOnly: true, agent: "decl",
			capture:      doctor.StatusLineNotWrapped,
			doctorStatus: doctor.Warn, doctorDetail: "not wrapped; plan usage is not captured (/cfg/settings.json is read-only)",
			doctorFix: "update statusLine in your config manager (`terma setup --print-config --harness decl` prints it), or make /cfg/settings.json (or its directory) writable and run `terma setup`",
			status:    "not wrapped — plan usage is NOT captured; /cfg/settings.json is read-only: update statusLine in your config manager (`terma setup --print-config --harness decl` prints it), or make it (or its directory) writable and run `terma setup`",
		},
		{
			name:         "never wrapped, read-only, no path",
			readOnly:     true,
			capture:      doctor.StatusLineNotWrapped,
			doctorStatus: doctor.Warn, doctorDetail: "not wrapped; plan usage is not captured (read-only)",
			doctorFix: "update statusLine in your config manager, or make it (or its directory) writable and run `terma setup`",
			status:    "not wrapped — plan usage is NOT captured; config is read-only: update statusLine in your config manager, or make it (or its directory) writable and run `terma setup`",
		},
		{
			name:         "switched off, read-only",
			st:           agents.StatusLineState{Disabled: true, ConfigPath: "/cfg/settings.json"},
			readOnly:     true,
			capture:      doctor.StatusLineSwitchedOff,
			doctorStatus: doctor.Warn, doctorDetail: `switched off ("enabled": false); plan usage is not captured (/cfg/settings.json is read-only)`,
			doctorFix: `remove "enabled": false (or set "enabled": true) in your config manager, or make /cfg/settings.json (or its directory) writable and run ` + "`terma setup`",
			status:    `switched off ("enabled": false) — plan usage is NOT captured; /cfg/settings.json is read-only: remove "enabled": false (or set "enabled": true) in your config manager, or make it (or its directory) writable and run ` + "`terma setup`",
		},
		{
			name:         "replaced, read-only",
			st:           agents.StatusLineState{Replaced: true, ConfigPath: "/cfg/settings.json"},
			readOnly:     true,
			capture:      doctor.StatusLineReplaced,
			doctorStatus: doctor.Warn, doctorDetail: "replaced by your own status line since terma wrapped it; plan usage is not captured (/cfg/settings.json is read-only)",
			doctorFix: "update statusLine in your config manager, or make /cfg/settings.json (or its directory) writable and run `terma setup`",
			status:    "replaced by your own since terma wrapped it — plan usage is NOT captured; /cfg/settings.json is read-only: update statusLine in your config manager, or make it (or its directory) writable and run `terma setup`",
		},
		{
			name:     "replaced, read-only, printable",
			st:       agents.StatusLineState{Replaced: true, ConfigPath: "/cfg/settings.json"},
			readOnly: true, agent: "decl",
			capture:      doctor.StatusLineReplaced,
			doctorStatus: doctor.Warn, doctorDetail: "replaced by your own status line since terma wrapped it; plan usage is not captured (/cfg/settings.json is read-only)",
			doctorFix: "update statusLine in your config manager (`terma setup --print-config --harness decl` prints it), or make /cfg/settings.json (or its directory) writable and run `terma setup`",
			status:    "replaced by your own since terma wrapped it — plan usage is NOT captured; /cfg/settings.json is read-only: update statusLine in your config manager (`terma setup --print-config --harness decl` prints it), or make it (or its directory) writable and run `terma setup`",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := doctor.ClassifyStatusLine(tc.st, tc.err)
			if v.Capture != tc.capture {
				t.Fatalf("capture = %v, want %v", v.Capture, tc.capture)
			}
			v.ReadOnly, v.Agent = tc.readOnly, tc.agent
			check := doctor.StatusLineCheck(v)
			if check.Status != tc.doctorStatus || check.Detail != tc.doctorDetail {
				t.Errorf("doctor = %v %q; want %v %q", check.Status, check.Detail, tc.doctorStatus, tc.doctorDetail)
			}
			if tc.doctorFix != "" && check.Fix != tc.doctorFix {
				t.Errorf("doctor fix = %q; want %q", check.Fix, tc.doctorFix)
			}
			got := doctor.StatusLineSummary(v)
			if got != tc.status {
				t.Errorf("status = %q; want %q", got, tc.status)
			}
			if tc.readOnly && (check.Fix == "terma setup" || strings.Contains(got, "(run ") || strings.Count(got, "/cfg/settings.json") > 1) {
				t.Errorf("read-only advice loops or repeats itself: fix %q, status %q", check.Fix, got)
			}
			capturing := v.Capture == doctor.StatusLineBehind || v.Capture == doctor.StatusLineDefault
			if (check.Status == doctor.Pass) != capturing || strings.HasPrefix(tc.status, "capturing") != capturing {
				t.Errorf("the commands disagree about whether %v captures", v.Capture)
			}
		})
	}
}

func TestHarnessVerdictInBothCommands(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("SHELL", "/bin/zsh")

	const otlp = "https://otel-dev.terma.ai"
	const project = "6796a71f-7949-40f1-bde8-b87a74071686"
	const elsewhere = "c970664b-ba35-4cdd-b7a9-d5acadb327f6"
	sending := harness.Status{Connected: true, Endpoint: otlp, ProjectID: project, Signals: harness.AllSignals}
	silent := harness.Status{Connected: true, Endpoint: otlp, ProjectID: project}
	other := harness.Status{Connected: true, Endpoint: otlp, ProjectID: elsewhere, Signals: harness.AllSignals}

	cases := []struct {
		name         string
		facts        doctor.HarnessFacts
		bound        bool
		route        doctor.Route
		doctorStatus doctor.Status
		doctorDetail string
		status       string
		statusOK     bool
	}{
		{
			name:  "machine-wide config sends to this project",
			facts: doctor.HarnessFacts{Status: sending}, bound: true,
			route:        doctor.RouteGlobal,
			doctorStatus: doctor.Pass, doctorDetail: "Claude Code → " + otlp,
			status: "→ connected", statusOK: true,
		},
		{
			name:  "reports to another project",
			facts: doctor.HarnessFacts{Status: other}, bound: true,
			route:        doctor.RouteOtherProject,
			doctorStatus: doctor.Fail, doctorDetail: "Claude Code reports to project " + elsewhere + ", not " + project,
			status: "→ reporting to project " + elsewhere + ", not this one — run `terma setup`", statusOK: false,
		},
		{
			name:  "routing not live, but the repository's policy makes it send",
			facts: doctor.HarnessFacts{Status: silent, RepoAsks: true, LocalScope: true}, bound: true,
			route:        doctor.RouteRepoDecides,
			doctorStatus: doctor.Pass, doctorDetail: "Claude Code → " + otlp + " (only where a repository asks); this repository asks",
			status: "→ connected; repositories decide what is sent", statusOK: true,
		},
		{
			name:  "silent machine-wide config, and this repository neither routes nor asks",
			facts: doctor.HarnessFacts{Status: silent, LocalScope: true}, bound: true,
			route:        doctor.RouteRepoDecides,
			doctorStatus: doctor.Fail, doctorDetail: "Claude Code → " + otlp + " (only where a repository asks); this repository does not route Claude Code to its project, so its sessions send nothing",
			status: "→ no telemetry: sessions here send nothing (run `terma setup`)", statusOK: false,
		},
		{
			name:  "silent machine-wide config, outside any installed repository",
			facts: doctor.HarnessFacts{Status: silent, LocalScope: true}, bound: false,
			route:        doctor.RouteRepoDecides,
			doctorStatus: doctor.Pass, doctorDetail: "Claude Code → " + otlp + " (only where a repository asks)",
			status: "→ connected; repositories decide what is sent", statusOK: true,
		},
		{
			name:  "silent config for an agent with no repository scope",
			facts: doctor.HarnessFacts{Status: silent}, bound: true,
			route:        doctor.RouteRepoDecides,
			doctorStatus: doctor.Fail, doctorDetail: "Claude Code → " + otlp + " (only where a repository asks); this repository does not route Claude Code to its project, so its sessions send nothing",
			status: "→ no telemetry: sessions here send nothing (run `terma setup`)", statusOK: false,
		},
		{
			name:  "not connected",
			facts: doctor.HarnessFacts{}, bound: true,
			route:        doctor.RouteNone,
			doctorStatus: doctor.Fail, doctorDetail: "Claude Code installed but not exporting to " + otlp,
			status: "→ not connected", statusOK: false,
		},
		{
			name:  "configuration unreadable",
			facts: doctor.HarnessFacts{Err: errors.New("permission denied")}, bound: true,
			route:        doctor.RouteNone,
			doctorStatus: doctor.Fail, doctorDetail: "Claude Code installed but not exporting to " + otlp,
			status: "(error)", statusOK: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			v := doctor.JudgeHarness(tc.facts, otlp, project)
			v.Name, v.DisplayName = "claude", "Claude Code"
			if v.Route != tc.route {
				t.Fatalf("route = %v, want %v", v.Route, tc.route)
			}
			check := doctor.HarnessCheck(testApp.agents, []doctor.HarnessVerdict{v}, otlp, project, tc.bound)
			if check.Status != tc.doctorStatus || check.Detail != tc.doctorDetail {
				t.Errorf("doctor = %v %q\n         want %v %q", check.Status, check.Detail, tc.doctorStatus, tc.doctorDetail)
			}
			got, ok := doctor.AgentSummary(v, tc.bound)
			if got != tc.status || ok != tc.statusOK {
				t.Errorf("status = %q, %v\n         want %q, %v", got, ok, tc.status, tc.statusOK)
			}
		})
	}
}
