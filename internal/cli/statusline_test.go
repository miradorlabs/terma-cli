package cli

import (
	"bytes"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
)

type liner struct {
	agentstest.Agent
	installed, removed *bool
}

func (l liner) InstallStatusLine() (bool, error) { *l.installed = true; return true, nil }
func (l liner) StatusLineState(string) (agents.StatusLineState, error) {
	return agents.StatusLineState{Installed: *l.installed}, nil
}
func (l liner) RemoveStatusLine() (bool, error) { *l.removed = true; return true, nil }

type switchedOff struct {
	agentstest.Agent
	on *bool
}

func (s switchedOff) InstallStatusLine() (bool, error) { *s.on = true; return true, nil }
func (s switchedOff) StatusLineState(string) (agents.StatusLineState, error) {
	return agents.StatusLineState{ConfigPath: "/home/dev/.agent/settings.json", Installed: *s.on, Disabled: !*s.on, Stacked: true}, nil
}
func (s switchedOff) RemoveStatusLine() (bool, error) { return false, nil }

func TestSetupStatusLineSaysWhenItSwitchesItBackOn(t *testing.T) {
	on := false
	app := &App{agents: agents.New(switchedOff{agentstest.Agent{ID: "one"}, &on})}
	var out bytes.Buffer
	ui := newSetupUI(&out, false)
	if err := app.setupStatusLine(&out, ui, []string{"one"}, false); err != nil {
		t.Fatal(err)
	}
	ui.printLines()
	if !on || !strings.Contains(out.String(), "switched back on") {
		t.Fatalf("on=%v output:\n%s", on, out.String())
	}
}

func TestSetupStatusLineFollowsTheSelection(t *testing.T) {
	var chosenIn, chosenOut, droppedIn, droppedOut bool
	chosen := liner{agentstest.Agent{ID: "one"}, &chosenIn, &chosenOut}
	dropped := liner{agentstest.Agent{ID: "two"}, &droppedIn, &droppedOut}
	app := &App{agents: agents.New(chosen, dropped)}
	var out bytes.Buffer
	if err := app.setupStatusLine(&out, newSetupUI(&out, false), []string{"one"}, false); err != nil {
		t.Fatal(err)
	}
	if !chosenIn || chosenOut || droppedIn || !droppedOut {
		t.Fatalf("chosen installed=%v removed=%v; dropped installed=%v removed=%v\n%s", chosenIn, chosenOut, droppedIn, droppedOut, out.String())
	}
}
