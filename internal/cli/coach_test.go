package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestStaleCoachSkillDirsAreOnlyTermaManagedCopies(t *testing.T) {
	home := t.TempDir()
	managed := filepath.Join(home, ".agents", "skills", staleCoachSkill)
	unmanaged := filepath.Join(home, ".claude", "skills", staleCoachSkill)
	for _, d := range []string{managed, unmanaged} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	meta, _ := json.Marshal(agents.ManagedSkillMetadata{SchemaVersion: agents.ManagedSkillMetadataVersion, SkillName: staleCoachSkill})
	if err := os.WriteFile(filepath.Join(managed, agents.ManagedSkillMetadataFile), meta, 0o644); err != nil {
		t.Fatal(err)
	}
	found := []agents.AgentTools{
		{Skills: []agents.Skill{{Name: staleCoachSkill, Path: "~/.agents/skills/" + staleCoachSkill, Managed: true}}},
		{Skills: []agents.Skill{{Name: staleCoachSkill, Path: unmanaged, Managed: true}, {Name: "other", Path: managed, Managed: true}}},
		{Skills: []agents.Skill{{Name: staleCoachSkill, Path: managed, Managed: true}}},
	}
	got := staleCoachSkillDirs(found, home)
	if len(got) != 1 || got[0] != managed {
		t.Fatalf("stale dirs = %v, want only %s", got, managed)
	}
}

func TestCoachSummaryFollowsTheNotificationsOptIn(t *testing.T) {
	useConfigDir(t, t.TempDir())
	dir := testApp.stateDir
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	none := func(string) string { return "" }
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "off (type `terma on`") {
		t.Fatalf("before opt-in = %q", got)
	}
	if _, err := (notifications.Command{Verb: "on"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "on, no guide (not downloaded yet), nudges: Balanced") {
		t.Fatalf("opted in = %q", got)
	}
	if _, err := coach.UseGuide(dir, "../coach/testdata/coach.md"); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "on, guide v5, nudges: Balanced") {
		t.Fatalf("with guide = %q", got)
	}
	if got := testApp.coachSummary(now, func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}); !strings.HasPrefix(got, "off (TERMA_COACH") {
		t.Fatalf("env off = %q", got)
	}
	if _, err := (notifications.Command{Verb: "snooze", Snooze: "1h"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "paused") {
		t.Fatalf("snoozed = %q", got)
	}
}

func TestTopLevelOnOffAndSnoozeSwitchTheCoach(t *testing.T) {
	useConfigDir(t, t.TempDir())
	if _, err := runTerma(t, "on"); err == nil || err.Error() != errTornDown.Error() {
		t.Fatalf("before setup = %v; want %q", err, errTornDown)
	}
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	t.Setenv(notifications.MuteEnv, "")
	t.Setenv(coach.OffEnv, "")
	if out, err := runTerma(t, "on"); err != nil || !strings.Contains(out, "Terma coach is on") || !notifications.Enabled(testApp.stateDir) {
		t.Fatalf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "snooze"); err != nil || !strings.Contains(out, "Terma coach paused until") {
		t.Fatalf("snooze = %q, %v", out, err)
	}
	if out, err := runTerma(t, "off"); err != nil || !strings.Contains(out, "Terma coach is off") || notifications.Enabled(testApp.stateDir) {
		t.Fatalf("off = %q, %v", out, err)
	}
}

func TestCoachPackReportsTheActiveSourceForTheProfile(t *testing.T) {
	path, err := filepath.Abs("../coach/testdata/coach.md")
	if err != nil {
		t.Fatal(err)
	}
	f := newFakeAuth(t)
	authSandbox(t, f)
	dir := testApp.stateDir
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	cred := storedSession(f)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	check := func(want string, args ...string) {
		t.Helper()
		out, err := runTerma(t, append([]string{"coach", "guide"}, args...)...)
		if err != nil || out != want+"\n" {
			t.Fatalf("guide %v = %q, %v, want %q", args, out, err, want)
		}
	}
	check("no guide (not downloaded yet)")
	body := "<!-- terma-coach version: 4 -->\n"
	for _, section := range coach.Sections {
		body += "<!-- section: " + section + " -->\nexample\n"
	}
	env := coach.Envelope{Account: cred.Account(), GuideID: coach.DefaultID, Version: 4, FormatMajor: coach.FormatMajor, Body: body}
	if err := coach.Publish(dir, env, nil); err != nil {
		t.Fatal(err)
	}
	check("server v4")
	check("coach guide override v5 is active.", "use", path)
	check("override v5")
	check("coach guide server v4 is active.", "reset")
	check("server v4")
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	check("no guide (not downloaded yet)")
	check("coach guide override v5 is active.", "use", path)
	check("coach guide reset; no guide (not downloaded yet).", "reset")
}

func TestCoachNudgesSubcommand(t *testing.T) {
	useConfigDir(t, t.TempDir())
	t.Setenv(notifications.NudgesEnv, "")
	if _, err := runTerma(t, "coach", "nudges"); err == nil || err.Error() != errTornDown.Error() {
		t.Fatalf("before setup = %v; want %q", err, errTornDown)
	}
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "coach", "nudges"); err != nil || out != ":: Terma coach nudges: Balanced\n" {
		t.Fatalf("default nudges = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "nudges", "guide"); err != nil || out != ":: Terma coach nudges set to Guide me.\n" {
		t.Fatalf("set guide = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "nudges"); err != nil || out != ":: Terma coach nudges: Guide me\n" {
		t.Fatalf("after set guide = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "nudges", "quiet"); err != nil || out != ":: Terma coach nudges set to Quiet.\n" {
		t.Fatalf("set quiet = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "nudges", "high"); err != nil || out != ":: Terma coach nudges set to Guide me.\n" {
		t.Fatalf("set legacy alias = %q, %v", out, err)
	}
	if _, err := runTerma(t, "coach", "nudges", "bogus"); err == nil || !strings.Contains(err.Error(), "guide") || !strings.Contains(err.Error(), "balanced") || !strings.Contains(err.Error(), "quiet") {
		t.Fatalf("invalid level err = %v", err)
	}
	if out, err := runTerma(t, "coach", "nudges"); err != nil || out != ":: Terma coach nudges: Guide me\n" {
		t.Fatalf("after invalid level = %q, %v", out, err)
	}
	t.Setenv(notifications.NudgesEnv, "quiet")
	if out, err := runTerma(t, "coach", "nudges"); err != nil || out != ":: Terma coach nudges: Quiet (overridden by TERMA_COACH_NUDGES)\n" {
		t.Fatalf("with env override = %q, %v", out, err)
	}
}
