//go:build !windows

package history

import (
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/routing"
)

func openCodeConfRig(e *confEnv) *ocRig {
	dir := filepath.Join(e.home, ".local", "share", "opencode")
	r := &ocRig{t: e.t, dataDir: dir, at: e.now.Add(-26 * time.Hour).UnixMilli()}
	ddl := ocDDL
	if _, err := os.Stat(filepath.Join(dir, "opencode.db")); err == nil {
		ddl = ""
	}
	r.db = r.open("opencode.db", ddl)
	return r
}

func openCodeConfID(tag, part string) string {
	return "ses_conf_" + strings.ToLower(tag) + part
}

func openCodeConfTool(callID, tool string, input ocObj, output string, meta ocObj) ocObj {
	state := ocObj{"status": "completed", "input": input, "output": output}
	if meta != nil {
		state["metadata"] = meta
	}
	return ocObj{"type": "tool", "callID": callID, "tool": tool, "state": state}
}

func openCodeConfV1Msg(r *ocRig, sid, mid string, at int64, data ocObj, parts ...ocObj) {
	r.exec(`INSERT INTO message VALUES (?, ?, ?, ?, ?)`, mid, sid, at, at+5, ocJSON(data))
	for i, p := range parts {
		r.exec(`INSERT INTO part VALUES (?, ?, ?, ?, ?, ?)`, fmt.Sprintf("%s-p%d", mid, i), mid, sid, at+1, at+1, ocJSON(p))
	}
}

func openCodeConfV1User(r *ocRig, sid, mid string, at int64, text string) {
	openCodeConfV1Msg(r, sid, mid, at, ocObj{"role": "user", "time": ocObj{"created": at}}, ocObj{"type": "text", "text": text})
}

func openCodeConfV1Reply(r *ocRig, sid, mid, parent, cwd string, at int64, out float64, reply string, tools ...ocObj) {
	data := ocObj{"role": "assistant", "parentID": parent, "modelID": "m", "providerID": "fake", "path": ocObj{"cwd": cwd},
		"tokens": ocObj{"input": 3, "output": out}, "cost": 0.01, "finish": "stop", "time": ocObj{"created": at, "completed": at + 4}}
	openCodeConfV1Msg(r, sid, mid, at, data, append([]ocObj{{"type": "text", "text": reply}}, tools...)...)
}

func openCodeConfV2Session(r *ocRig, id, dir, title string, created int64, forkOf, boundary any) {
	r.exec(`INSERT INTO session_v2 VALUES (?, 'p', NULL, ?, ?, 's', ?, ?, '2.4.4', ?, ?, NULL, NULL, NULL)`, id, forkOf, boundary, dir, title, created, created+1)
}

func openCodeConfV2Msg(r *ocRig, sid, mid, kind string, seq, at int64, data ocObj, parts ...ocObj) {
	r.exec(`INSERT INTO session_message VALUES (?, ?, ?, ?, ?, ?, ?)`, mid, sid, kind, seq, at, at+4, ocJSON(data))
	for i, p := range parts {
		var call any
		if id, ok := p["callID"].(string); ok {
			call = id
		}
		r.exec(`INSERT INTO session_part VALUES (?, ?, ?, ?, ?, ?, ?, ?)`, mid, sid, i, p["type"], call, at+1, at+1, ocJSON(p))
	}
}

func openCodeConfV2Reply(r *ocRig, sid, mid string, seq, at int64, out float64, reply string, tools ...ocObj) {
	data := ocObj{"model": ocObj{"id": "m", "providerID": "fake"}, "tokens": ocObj{"input": 3, "output": out}, "cost": 0.01, "finish": "stop", "time": ocObj{"created": at, "completed": at + 4}}
	openCodeConfV2Msg(r, sid, mid, "assistant", seq, at, data, append([]ocObj{{"type": "text", "text": reply}}, tools...)...)
}

func openCodeConfSession(e *confEnv, tag, repo string) confSession {
	r := openCodeConfRig(e)
	id := openCodeConfID(tag, "")
	c := "CNRY" + tag
	r.v1(id, "", repo, c+"TITLE")
	openCodeConfV1User(r, id, id+"-u1", r.at+100, c+"PROMPT")
	openCodeConfV1Reply(r, id, id+"-a1", id+"-u1", repo, r.at+110, 13, c+"REPLY",
		openCodeConfTool("c1", "bash", ocObj{"command": "echo " + c + "TOOLARG"}, c+"TOOLRES", nil),
		openCodeConfTool("c2", "write", ocObj{"filePath": "notes.go", "content": c + "WRITE"}, "ok", nil))
	openCodeConfV1User(r, id, id+"-u2", r.at+200, c+"PROMPT2")
	openCodeConfV1Reply(r, id, id+"-a2", id+"-u2", repo, r.at+210, 29, c+"REPLY2")
	openCodeConfV1Msg(r, id, id+"-a3", r.at+220, ocObj{"role": "assistant", "parentID": id + "-u2", "modelID": "m", "providerID": "fake", "path": ocObj{"cwd": repo},
		"error": ocObj{"name": "APIError", "data": ocObj{"message": c + "ERR"}}, "time": ocObj{"created": r.at + 220}})
	return confSession{id: id, prompt: []string{c + "PROMPT", c + "REPLY", c + "PROMPT2", c + "REPLY2", c + "TITLE"}, tool: []string{c + "TOOLARG", c + "TOOLRES", c + "WRITE"},
		fullOnly: []string{c + "ERR"}, tokens: []int64{13, 29, 0}}
}

func openCodeConfFork(e *confEnv, tag string) confFork {
	r := openCodeConfRig(e)
	orig, fork := openCodeConfID(tag, "_orig"), openCodeConfID(tag, "_fork")
	c := "CNRY" + tag
	openCodeConfV2Session(r, orig, e.repoA, c+"TITLEPRE", r.at, nil, nil)
	openCodeConfV2Session(r, fork, e.repoA, c+"TITLEPRE (fork #1)", r.at+500, orig, ocJSON(ocObj{"type": "through", "messageID": fork + "-m2"}))
	for _, sid := range []string{orig, fork} {
		openCodeConfV2Msg(r, sid, sid+"-m1", "user", 1, r.at+100, ocObj{"text": c + "PREPROMPT"})
		openCodeConfV2Reply(r, sid, sid+"-m2", 2, r.at+110, 7, c+"PREREPLY")
	}
	openCodeConfV2Msg(r, fork, fork+"-m3", "user", 3, r.at+600, ocObj{"text": c + "POSTPROMPT"})
	openCodeConfV2Reply(r, fork, fork+"-m4", 4, r.at+610, 19, c+"POSTREPLY")
	return confFork{origID: orig, forkID: fork, preFork: []string{c + "PREPROMPT", c + "PREREPLY"}, preTitle: c + "TITLEPRE", postFork: []string{c + "POSTPROMPT", c + "POSTREPLY"}, postTokens: []int64{19}}
}

func openCodeConfV1Fork(e *confEnv, tag string) confFork {
	r := openCodeConfRig(e)
	orig, fork := openCodeConfID(tag, "_orig"), openCodeConfID(tag, "_fork")
	c := "CNRY" + tag
	r.v1(orig, "", e.repoA, c+"TITLEPRE")
	r.exec(`INSERT INTO session VALUES (?, 'p', NULL, 's', ?, ?, '1.19.6', ?, ?, NULL)`, fork, e.repoA, c+"TITLEPRE (fork #1)", r.at+500, r.at+501)
	for _, sid := range []string{orig, fork} {
		openCodeConfV1User(r, sid, sid+"-u1", r.at+100, c+"PREPROMPT")
		openCodeConfV1Reply(r, sid, sid+"-a1", sid+"-u1", e.repoA, r.at+110, 7, c+"PREREPLY")
	}
	openCodeConfV1User(r, fork, fork+"-u2", r.at+600, c+"POSTPROMPT")
	openCodeConfV1Reply(r, fork, fork+"-a2", fork+"-u2", e.repoA, r.at+610, 19, c+"POSTREPLY")
	return confFork{origID: orig, forkID: fork, preFork: []string{c + "PREPROMPT", c + "PREREPLY"}, preTitle: c + "TITLEPRE", postFork: []string{c + "POSTPROMPT", c + "POSTREPLY"}, postTokens: []int64{19}}
}

func openCodeConfSubagent(e *confEnv, tag string) confSubagent {
	r := openCodeConfRig(e)
	parent, child := openCodeConfID(tag, "_parent"), openCodeConfID(tag, "_child")
	c := "CNRY" + tag
	r.v1(parent, "", e.repoA, c+"PARENTTITLE")
	openCodeConfV1User(r, parent, parent+"-u1", r.at+100, c+"PARENT")
	openCodeConfV1Reply(r, parent, parent+"-a1", parent+"-u1", e.repoA, r.at+110, 5, c+"PARENTREPLY",
		openCodeConfTool("t1", "task", ocObj{"prompt": c + "BRIEF", "description": "look around"}, "done", ocObj{"sessionId": child}))
	r.v1(child, parent, e.repoA, "Look around (@general subagent)")
	openCodeConfV1User(r, child, child+"-u1", r.at+120, c+"BRIEF")
	openCodeConfV1Reply(r, child, child+"-a1", child+"-u1", e.repoA, r.at+130, 9, c+"CHILD")
	return confSubagent{parentID: parent, childID: child, parentPrompt: c + "PARENT", brief: c + "BRIEF", child: c + "CHILD", parentTokens: []int64{5}, childTokens: 9}
}

func openCodeConfSplit(e *confEnv, tag string) confSplit {
	r := openCodeConfRig(e)
	id := openCodeConfID(tag, "")
	c := "CNRY" + tag
	openCodeConfV2Session(r, id, e.repoA, c+"TITLE", r.at, nil, nil)
	openCodeConfV2Msg(r, id, id+"-m1", "user", 1, r.at+100, ocObj{"text": c + "APROMPT"})
	openCodeConfV2Reply(r, id, id+"-m2", 2, r.at+110, 3, c+"AREPLY", openCodeConfTool("c1", "bash", ocObj{"command": "echo " + c + "ADONEARG"}, c+"ADONERES", nil))
	openCodeConfV2Msg(r, id, id+"-m3", "location-switched", 3, r.at+200, ocObj{"location": ocObj{"directory": e.repoB}, "previous": ocObj{"location": ocObj{"directory": e.repoA}}})
	openCodeConfV2Msg(r, id, id+"-m4", "user", 4, r.at+300, ocObj{"text": c + "BPROMPT"})
	openCodeConfV2Reply(r, id, id+"-m5", 5, r.at+310, 4, c+"BREPLY")
	return confSplit{id: id, inA: []string{c + "APROMPT", c + "AREPLY", c + "ADONEARG", c + "ADONERES"}, inB: []string{c + "BPROMPT", c + "BREPLY"}, nowhere: []string{c + "TITLE"}, tokensA: []int64{3}, tokensB: []int64{4}}
}

func openCodeConfEdits(e *confEnv, tag string, targets []string) string {
	r := openCodeConfRig(e)
	id := openCodeConfID(tag, "")
	r.v1(id, "", e.repoA, "Edits")
	openCodeConfV1User(r, id, id+"-u1", r.at+100, "CNRY"+tag+"PROMPT")
	var tools []ocObj
	for i, target := range targets {
		tools = append(tools, openCodeConfTool(fmt.Sprintf("w%d", i), "write", ocObj{"filePath": target, "content": "package x\n"}, "ok", nil))
	}
	openCodeConfV1Reply(r, id, id+"-a1", id+"-u1", e.repoA, r.at+110, 3, "done", tools...)
	return id
}

func openCodeConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps:     openCodeConformanceCaps(),
		calls:    openCodeConformanceCalls(),
		session:  openCodeConfSession,
		fork:     openCodeConfFork,
		subagent: openCodeConfSubagent,
		split:    openCodeConfSplit,
		edits:    openCodeConfEdits,
	}
}

func TestOpenCodeConformanceV1Fork(t *testing.T) {
	_, srcs := historySources(t)
	for _, src := range srcs {
		if src.Name() != "opencode" {
			continue
		}
		drv := openCodeConformanceDriver()
		e := newConfEnv(t, src, drv)
		f := openCodeConfV1Fork(e, "FV")
		rs := NewRouteState("acc1", "default", "enr-p", "project-p")
		rs.MarkDone(src.SourceSystem(), f.origID, e.now.Add(-time.Hour), 1, 1)
		if err := SaveState(e.stateDir, rs); err != nil {
			t.Fatal(err)
		}
		c := e.upload(conformanceRoutingState(e.now), []string{src.Name()})
		calls, bad := drv.calls.calls(c, e.sessionOf)
		confReport(t, "v1 fork", append(bad, checkForkConservation(c.raw(""), calls, f, drv.caps.forkTitle)...))
		return
	}
	t.Fatal("opencode is not a registered history source")
}

func TestReviewOpenCodeTypedPart(t *testing.T) {
	_, sources := historySources(t)
	for _, src := range sources {
		if src.Name() != "opencode" {
			continue
		}
		for _, kind := range []string{"v1-tool", "v2-tool", "v2-text", "v2-prompt"} {
			t.Run(kind, func(t *testing.T) {
				e := newConfEnv(t, src, conformanceDrivers()[src.Name()])
				r := openCodeConfRig(e)
				id := openCodeConfID("loss", "_part")
				part := openCodeConfTool("call", "bash", ocObj{}, "ok", nil)
				part["state"].(ocObj)["title"] = 42
				if kind == "v1-tool" {
					r.v1(id, "", e.repoA, "title")
					openCodeConfV1User(r, id, "msg1", r.at+100, "hello")
					openCodeConfV1Reply(r, id, "msg2", "msg1", e.repoA, r.at+110, 7, "reply", part)
				} else {
					openCodeConfV2Session(r, id, e.repoA, "title", r.at, nil, nil)
					openCodeConfV2Msg(r, id, "msg1", "user", 1, r.at+100, ocObj{"text": "hello"})
					if kind == "v2-prompt" {
						openCodeConfV2Reply(r, id, "msg2", 2, r.at+110, 7, "reply")
						openCodeConfV2Msg(r, id, "msg3", "user", 3, r.at+200, ocObj{"content": []ocObj{{"type": "text", "text": 42}}})
					} else {
						if kind == "v2-text" {
							part = ocObj{"type": "text", "text": 42}
						}
						openCodeConfV2Reply(r, id, "msg2", 2, r.at+110, 7, "reply", part)
					}
				}
				if err := r.db.Close(); err != nil {
					t.Fatal(err)
				}
				c := new(reviewCapture)
				srv := httptest.NewServer(c)
				defer srv.Close()
				st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
				st.Profile = "default"
				o := uploadOpts(e.stateDir, st, srv, e.now, src)
				o.Filter = confFilter()
				o.ConsentFor = selectedAgents(src.Name())
				o.ReviewUploads = true
				o.UserIDFor = func(routing.Project, string) string { return "person" }
				if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 1 {
					t.Fatal(sum, err)
				}
				requireLossOutcome(t, c, true)
			})
		}
		return
	}
	t.Fatal("source not registered")
}
