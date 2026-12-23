package cli

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/coach"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/notifications"
)

func TestCoachSummaryFollowsTheNotificationsOptIn(t *testing.T) {
	useConfigDir(t, t.TempDir())
	dir := testApp.stateDir
	now := time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
	none := func(string) string { return "" }
	if got := testApp.coachSummary(now, none); got != "off (type `terma coach` for options)" {
		t.Fatalf("before opt-in = %q", got)
	}
	if _, err := (notifications.Command{Verb: "on"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "on, no guide downloaded yet") {
		t.Fatalf("opted in = %q", got)
	}
	if _, err := coach.UseGuide(dir, "../coach/testdata/coach.md"); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "on, override guide v10") {
		t.Fatalf("with guide = %q", got)
	}
	if got := testApp.coachSummary(now, func(k string) string {
		if k == coach.OffEnv {
			return "off"
		}
		return ""
	}); !strings.HasPrefix(got, "off: TERMA_COACH=off is set") {
		t.Fatalf("env off = %q", got)
	}
	if _, err := (notifications.Command{Verb: "snooze"}).Run(dir, now, nil, notifications.InAgent); err != nil {
		t.Fatal(err)
	}
	if got := testApp.coachSummary(now, none); !strings.HasPrefix(got, "paused") {
		t.Fatalf("snoozed = %q", got)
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
	check("no coach guide downloaded yet")
	body := "<!-- terma-coach version: 4 -->\n<!-- section: core -->\nexample\n"
	env := coach.Envelope{Account: cred.Account(), GuideID: coach.DefaultID, Version: 4, FormatMajor: coach.FormatMajor, Body: body}
	if err := coach.Publish(dir, env, nil); err != nil {
		t.Fatal(err)
	}
	check("server v4")
	check("coach guide override v10 is active.", "use", path)
	check("override v10")
	check("coach guide server v4 is active.", "reset")
	check("server v4")
	if err := saveSignIn(testApp.dir, storedSessionOf(f, "u-2")); err != nil {
		t.Fatal(err)
	}
	check("no coach guide downloaded yet")
	check("coach guide override v10 is active.", "use", path)
	check("no coach guide downloaded yet", "reset")
}

const missingGuide = "No coach guide has been downloaded yet, so your agents get no coaching until one is."

func TestCoachCommand(t *testing.T) {
	useConfigDir(t, t.TempDir())
	t.Setenv(notifications.CoachEnv, "")
	if _, err := runTerma(t, "coach", "on"); err == nil || err.Error() != errTornDown.Error() {
		t.Fatalf("before setup = %v; want %q", err, errTornDown)
	}
	if err := config.MarkStateReady(testApp.stateDir); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"coach"}, {"coach", "help"}, {"coach", "--help"}} {
		out, err := runTerma(t, args...)
		if err != nil || !strings.HasPrefix(out, "Terma coach is off.\n\n  terma coach on ") || strings.Contains(out, "nudges") {
			t.Errorf("%v = %q, %v; want the menu", args, out, err)
		}
	}
	if out, err := runTerma(t, "coach", "on"); err != nil || out != "Terma coach is on (experimental). Type `terma coach` to see its options.\n\n"+missingGuide+"\n" || !notifications.Enabled(testApp.stateDir) {
		t.Fatalf("on = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach"); err != nil || !strings.HasPrefix(out, "Terma coach is on.\n") || !strings.HasSuffix(out, "\n\n"+missingGuide+"\n") {
		t.Fatalf("menu when on = %q, %v", out, err)
	}
	if _, err := coach.UseGuide(testApp.stateDir, "../coach/testdata/coach.md"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTerma(t, "coach"); err != nil || strings.Contains(out, missingGuide) {
		t.Fatalf("menu with a guide = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "snooze"); err != nil || !strings.HasPrefix(out, "Terma coach paused until ") {
		t.Fatalf("snooze = %q, %v", out, err)
	}
	if out, err := runTerma(t, "coach", "off"); err != nil || !strings.HasPrefix(out, "Terma coach is off.") || notifications.Enabled(testApp.stateDir) {
		t.Fatalf("off = %q, %v", out, err)
	}
	for _, args := range [][]string{{"coach", "nudges"}, {"coach", "nudges", "quiet"}, {"coach", "stop"}, {"coach", "snooze", "1h"}} {
		if _, err := runTerma(t, args...); err == nil || !strings.Contains(err.Error(), "run `terma coach` to see the options") {
			t.Errorf("%v = %v; want an unknown-command error", args, err)
		}
	}
	for _, gone := range []string{"on", "off", "snooze", "notifications"} {
		if _, err := runTerma(t, gone); err == nil {
			t.Errorf("`terma %s` still runs", gone)
		}
	}
}

func TestTheFirstGuideIsFetchedAtOnce(t *testing.T) {
	f := newFakeAuth(t)
	authSandbox(t, f)
	f.coachGuide = &api.CoachGuide{GuideID: coach.DefaultID, Version: 4, FormatMajor: coach.FormatMajor, Body: "<!-- terma-coach version: 4 -->\n<!-- section: core -->\nexample\n"}
	dir := testApp.stateDir
	if err := config.MarkStateReady(dir); err != nil {
		t.Fatal(err)
	}
	cred := storedSession(f)
	if err := saveSignIn(testApp.dir, cred); err != nil {
		t.Fatal(err)
	}
	fetched := func(when, account string) {
		t.Helper()
		if d := coach.Load(dir, account); d.Source != coach.SourceServer || d.Version != 4 {
			t.Fatalf("%s: guide = %q v%d, want the server's", when, d.Source, d.Version)
		}
		if err := coach.WipeServer(dir, ""); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runTerma(t, "coach", "on"); err != nil || strings.Contains(out, missingGuide) {
		t.Fatalf("on = %q, %v", out, err)
	}
	fetched("opting in", cred.Account())
	if out, err := runTerma(t, "coach", "guide", "sync"); err != nil || out != "" {
		t.Fatalf("sync = %q, %v", out, err)
	}
	fetched("the hook's detached sync", cred.Account())
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	next := storedSessionOf(f, "u-2")
	if err := testApp.storeLogin(t.Context(), cfg, next, nil, t.Output()); err != nil {
		t.Fatal(err)
	}
	fetched("signing in", next.Account())
	if _, err := (notifications.Command{Verb: "off"}).Run(dir, time.Now(), nil, notifications.InShell); err != nil {
		t.Fatal(err)
	}
	if _, err := runTerma(t, "coach", "guide", "sync"); err != nil || coach.Load(dir, next.Account()).Loaded() {
		t.Fatalf("fetched a guide with the coach off (%v)", err)
	}
}
