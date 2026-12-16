//go:build soak

package history

import (
	"encoding/base64"
	"fmt"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type soakCorpus struct {
	home     string
	repoA    string
	repoB    string
	sessions int
	bytes    int64
}

func newSoakEnv(t *testing.T, home string) *confEnv {
	t.Helper()
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	e := &confEnv{t: t, home: home, now: time.Now(), stateDir: filepath.Join(home, "unused-state")}
	e.repoA = e.gitRepo("repo-a", confRemoteA)
	e.repoB = e.gitRepo("repo-b", confRemoteB)
	e.repoC = e.gitRepo("repo-c", confRemoteC)
	return e
}

func soakWords(r *rand.Rand, n int) string {
	words := []string{"the", "build", "failed", "because", "module", "cache", "missing", "retry", "parser", "session", "upload", "chunk", "ledger", "network", "token", "refresh", "wave", "family", "router", "policy"}
	var sb strings.Builder
	sb.Grow(n + 16)
	for sb.Len() < n {
		sb.WriteString(words[r.IntN(len(words))])
		sb.WriteByte(' ')
	}
	return sb.String()[:n]
}

func soakNoise(r *rand.Rand, n int) string {
	raw := make([]byte, n*3/4+3)
	for i := range raw {
		raw[i] = byte(r.Uint32())
	}
	return base64.RawStdEncoding.EncodeToString(raw)[:n]
}

func soakTS(base time.Time, i int) string {
	return base.Add(time.Duration(i) * time.Second).UTC().Format(time.RFC3339)
}

func soakClaudeSession(e *confEnv, tag, repo string, turns, textBytes int, noise bool, r *rand.Rand) int64 {
	id := confID(tag, 1)
	base := time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC)
	var lines []any
	var total int64
	for i := range turns {
		text := soakWords(r, textBytes)
		if noise {
			text = soakNoise(r, textBytes)
		}
		total += int64(len(text))
		lines = append(lines,
			claudeConfUser(id, repo, soakTS(base, 2*i), "prompt "+tag+" "+fmt.Sprint(i)),
			claudeConfAssistant(id, repo, soakTS(base, 2*i+1), fmt.Sprintf("req-%s-%d", tag, i), "end_turn", 7, claudeConfText(text)),
		)
	}
	e.write(claudeConfPath(e, tag, id)+".jsonl", confLines(lines...))
	return total
}

func soakClaudeSingleRecord(e *confEnv, tag, repo string, size int, r *rand.Rand) {
	id := confID(tag, 1)
	base := time.Date(2026, 11, 2, 9, 0, 0, 0, time.UTC)
	e.write(claudeConfPath(e, tag, id)+".jsonl", confLines(
		claudeConfUser(id, repo, soakTS(base, 0), "giant prompt "+tag),
		claudeConfAssistant(id, repo, soakTS(base, 1), "req-"+tag, "end_turn", 9, claudeConfText(soakNoise(r, size))),
	))
}

func soakCopilotSession(e *confEnv, n int, tag, repo string, turns, textBytes int, r *rand.Rand) {
	id := fmt.Sprintf("c0c0c0c0-0000-4000-8000-%012x", n)
	j := copilotConfStart(e, id, repo)
	for i := range turns {
		copilotConfTurn(j, id, fmt.Sprintf("i%d", i), "prompt "+tag, soakWords(r, textBytes), 3)
	}
	copilotConfWrite(e, id, j, map[string]any{"cwd": repo, "name": "soak " + tag})
}

func soakOpenCodeRig(e *confEnv) *ocRig {
	r := openCodeConfRig(e)
	r.db.SetMaxOpenConns(1)
	r.exec("PRAGMA synchronous=OFF")
	r.exec("PRAGMA journal_mode=MEMORY")
	return r
}

func soakOpenCodeSession(r *ocRig, tag, repo string, turns, textBytes int, rnd *rand.Rand) {
	id := openCodeConfID(tag, "")
	r.v1(id, "", repo, "soak "+tag)
	r.exec("BEGIN")
	for i := range turns {
		at := r.at + int64(i)*20
		openCodeConfV1User(r, id, fmt.Sprintf("%s-u%d", id, i), at, "prompt "+tag)
		openCodeConfV1Reply(r, id, fmt.Sprintf("%s-a%d", id, i), fmt.Sprintf("%s-u%d", id, i), repo, at+10, 3, soakWords(rnd, textBytes))
	}
	r.exec("COMMIT")
}

func soakSmallCorpus(t *testing.T, home string, perSource map[string]int) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	c := soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB}
	r := rand.New(rand.NewPCG(1, 2))
	drivers := conformanceDrivers()
	for i := range perSource["claude"] {
		c.bytes += soakClaudeSession(e, fmt.Sprintf("cl%05d", i), e.repoA, 3, 600, false, r)
		c.sessions++
	}
	for i := range perSource["codex"] {
		drivers["codex"].session(e, fmt.Sprintf("cx%05d", i), e.repoA)
		c.sessions++
	}
	for i := range perSource["copilot"] {
		soakCopilotSession(e, i, fmt.Sprintf("cp%05d", i), e.repoA, 3, 600, r)
		c.sessions++
	}
	if n := perSource["opencode"]; n > 0 {
		rig := soakOpenCodeRig(e)
		for i := range n {
			soakOpenCodeSession(rig, fmt.Sprintf("oc%05d", i), e.repoA, 3, 600, r)
			c.sessions++
		}
		_ = rig.db.Close()
	}
	for i := range perSource["antigravity"] {
		drivers["antigravity"].session(e, fmt.Sprintf("ag%05d", i), e.repoA)
		c.sessions++
	}
	return c
}

func soakGiantCorpus(t *testing.T, home string, giantMB int) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	c := soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB}
	r := rand.New(rand.NewPCG(3, 4))
	turnBytes := 60 << 10
	turns := giantMB << 20 / turnBytes
	soakCopilotSession(e, 900001, "cpgiant1", e.repoA, turns, turnBytes, r)
	soakCopilotSession(e, 900002, "cpgiant2", e.repoA, turns/2, turnBytes, r)
	rig := soakOpenCodeRig(e)
	soakOpenCodeSession(rig, "ocgiant1", e.repoA, turns, turnBytes, r)
	_ = rig.db.Close()
	soakClaudeSession(e, "clgiant1", e.repoA, turns/2, turnBytes, false, r)
	soakClaudeSingleRecord(e, "clbigrec1", e.repoA, 6<<20, r)
	soakClaudeSingleRecord(e, "clbigrec2", e.repoA, 5<<20+512<<10, r)
	for i := range 40 {
		soakClaudeSession(e, fmt.Sprintf("clfill%03d", i), e.repoA, 3, 600, false, r)
	}
	c.sessions = 46
	return c
}

func soakRateCorpus(t *testing.T, home string, perProject, textBytes int) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	c := soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB}
	r := rand.New(rand.NewPCG(5, 6))
	for i := range perProject {
		c.bytes += soakClaudeSession(e, fmt.Sprintf("ra%04d", i), e.repoA, 1, textBytes, true, r)
		c.bytes += soakClaudeSession(e, fmt.Sprintf("rb%04d", i), e.repoB, 1, textBytes, true, r)
		c.sessions += 2
	}
	return c
}

func soakKillCorpus(t *testing.T, home string) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	c := soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB}
	r := rand.New(rand.NewPCG(7, 8))
	for i := range 6 {
		c.bytes += soakClaudeSession(e, fmt.Sprintf("kbig%02d", i), e.repoA, 40, 100<<10, true, r)
		c.sessions++
	}
	for i := range 30 {
		c.bytes += soakClaudeSession(e, fmt.Sprintf("ksmall%02d", i), e.repoA, 2, 4<<10, true, r)
		c.sessions++
	}
	return c
}

func soakOneRecordCorpus(t *testing.T, home string, size int) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	r := rand.New(rand.NewPCG(9, 10))
	soakClaudeSingleRecord(e, "slowrec1", e.repoA, size, r)
	soakClaudeSingleRecord(e, "slowrec2", e.repoA, size, r)
	return soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB, sessions: 2, bytes: 2 * int64(size)}
}

func soakHoldingsCorpus(t *testing.T, home string, n int) soakCorpus {
	t.Helper()
	e := newSoakEnv(t, home)
	c := soakCorpus{home: home, repoA: e.repoA, repoB: e.repoB}
	r := rand.New(rand.NewPCG(11, 12))
	for i := range n {
		soakClaudeSession(e, fmt.Sprintf("h%05d", i), e.repoA, 1, 300, false, r)
		c.sessions++
	}
	return c
}

func writeSoakResult(t *testing.T, file *os.File, agent, kind string, index int) {
	t.Helper()
	const size = (64 << 20) - 4096
	if kind == "wide" || kind == "large-parts" {
		fmt.Fprint(file, "[{")
		count := 4
		if kind == "wide" {
			count = 1
			for i := range 100000 {
				fmt.Fprintf(file, `"field%d":0,`, i)
			}
		}
		part := strings.Repeat("x", 4<<20)
		for i := range count {
			if i > 0 {
				fmt.Fprint(file, "},{")
			}
			fmt.Fprintf(file, `"type":"text","text":"%s"`, part)
		}
		fmt.Fprint(file, "}]")
		return
	}
	if kind == "parts" {
		part, count := `{"text":"x"}`, 4800000
		if agent == "claude" {
			part, count = `{"type":"text","text":"x"}`, 2400000
		}
		fmt.Fprint(file, "[", part)
		block := strings.Repeat(","+part, 1000)
		for range (count - 1) / 1000 {
			if _, err := file.WriteString(block); err != nil {
				t.Fatal(err)
			}
		}
		fmt.Fprint(file, strings.Repeat(","+part, (count-1)%1000), "]")
		return
	}
	block := strings.Repeat(`\n`, 2048)
	n := 512
	if kind == "escaped" {
		n = size / len(block)
	} else if index >= 8 {
		block = strings.Repeat("a", 4096)
		n = size / len(block)
	}
	fmt.Fprint(file, `"`)
	for range n {
		if _, err := file.WriteString(block); err != nil {
			t.Fatal(err)
		}
	}
	fmt.Fprint(file, `"`)
}
