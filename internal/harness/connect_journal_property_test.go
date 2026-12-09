package harness

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
	"unicode/utf8"
)

func propEnvSnapshot(env map[string]string) map[string]string {
	out := make(map[string]string, len(env))
	maps.Copy(out, env)
	return out
}

func propPtrEqual(a, b *string) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

func propRandomEnv(rng *rand.Rand, keys []string) map[string]string {
	env := map[string]string{}
	for _, k := range keys {
		switch rng.IntN(4) {
		case 0:
		case 1:
			env[k] = ""
		case 2:
			env[k] = fmt.Sprintf("user-%s-%d", k, rng.IntN(5))
		default:
			env[k] = fmt.Sprintf("pre-%d", rng.IntN(100))
		}
	}
	return env
}

func propConnectSets(rng *rand.Rand, env map[string]string, keys []string, tag string) (map[string]string, map[string]string) {
	installing, clearing := map[string]string{}, map[string]string{}
	for _, k := range keys {
		if v, ok := env[k]; ok && rng.IntN(3) == 0 {
			clearing[k] = v
		}
		if rng.IntN(2) == 0 {
			continue
		}
		if rng.IntN(5) == 0 {
			installing[k] = ""
		} else {
			installing[k] = fmt.Sprintf("terma-%s-%s", tag, k)
		}
	}
	return installing, clearing
}

func propConnect(t *testing.T, dir string, m journalModel, j *Journal, env, installing, clearing map[string]string, where string) *Journal {
	t.Helper()
	existing := maps.Clone(env)
	for k := range clearing {
		delete(existing, k)
	}
	j = NewJournal("agent", "/cfg/prop", existing, installing, clearing, nil, j)
	m.connect(env, installing, clearing)
	if dir != "" {
		if err := j.Save(dir); err != nil {
			t.Fatalf("%s: Save: %v", where, err)
		}
		loaded, err := LoadJournal(dir, "agent", "/cfg/prop")
		if err != nil || loaded == nil {
			t.Fatalf("%s: LoadJournal = (%+v, %v)", where, loaded, err)
		}
		j = loaded
	}
	m.check(t, where, j)
	return j
}

func propDisconnect(t *testing.T, m journalModel, j *Journal, env map[string]string, where string) *Journal {
	t.Helper()
	before := propEnvSnapshot(env)
	res, remaining := j.Apply(env)
	checkNoClobber(t, where, j, before, env)
	want := propEnvSnapshot(before)
	wantRes := m.disconnect(want)
	if !maps.Equal(env, want) {
		t.Fatalf("%s: env after Apply=%#v, model %#v", where, env, want)
	}
	slices.Sort(res.Skipped)
	slices.Sort(wantRes.Skipped)
	if res.Restored != wantRes.Restored || res.Removed != wantRes.Removed || !slices.Equal(res.Skipped, wantRes.Skipped) {
		t.Fatalf("%s: result=%+v, model %+v", where, res, wantRes)
	}
	if remaining.Empty() {
		remaining = nil
	}
	m.check(t, where+" remaining", remaining)
	return remaining
}

func TestJournalCleanConnectReconnectDisconnectRestoresExactEnvProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x4a4f5552, 0x0123456789abcdef))
	keys := []string{"K0", "K1", "K2", "K3", "C0", "C1"}
	allKeys := slices.Concat(keys, []string{"UNTOUCHED"})
	dir := t.TempDir()

	for iter := range 400 {
		origEnv := propRandomEnv(rng, allKeys)
		env := propEnvSnapshot(origEnv)
		m := journalModel{}
		var journal *Journal

		for round := range 1 + rng.IntN(5) {
			where := fmt.Sprintf("iter %d round %d", iter, round)
			installing, clearing := propConnectSets(rng, env, keys, fmt.Sprintf("%d-%d", iter, round))
			saveDir := ""
			if rng.IntN(3) == 0 {
				saveDir = dir
			}
			journal = propConnect(t, saveDir, m, journal, env, installing, clearing, where)
			for k, prev := range journal.Previous {
				wantOrig, existed := origEnv[k]
				if want := map[bool]*string{true: &wantOrig}[existed]; !propPtrEqual(prev, want) {
					t.Fatalf("%s key %s: Previous=%v, want the original %v", where, k, prev, want)
				}
			}
			for k, v := range journal.Cleared {
				if orig, ok := origEnv[k]; !ok || orig != v {
					t.Fatalf("%s key %s: Cleared=%q, want the original %q", where, k, v, origEnv[k])
				}
			}
		}

		res, remaining := journal.Apply(env)
		if !maps.Equal(env, origEnv) {
			t.Fatalf("iter %d: restored env=%#v, want exact original %#v", iter, env, origEnv)
		}
		if len(res.Skipped) != 0 {
			t.Fatalf("iter %d: clean disconnect skipped keys %v", iter, res.Skipped)
		}
		if !remaining.Empty() {
			t.Fatalf("iter %d: clean disconnect left a journal %+v", iter, remaining)
		}
		if err := DeleteJournal(dir, "agent", "/cfg/prop"); err != nil {
			t.Fatalf("iter %d: DeleteJournal: %v", iter, err)
		}
	}
}

func TestJournalUserEditsAndDeletesNeverClobberedProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x55534552, 0xfedcba9876543210))
	keys := []string{"A", "B", "C", "X", "Y"}
	allKeys := slices.Concat(keys, []string{"KEEP"})
	dir := t.TempDir()

	for iter := range 400 {
		env := propRandomEnv(rng, allKeys)
		m := journalModel{}
		var journal *Journal

		for step := range 1 + rng.IntN(14) {
			where := fmt.Sprintf("iter %d step %d", iter, step)
			op := rng.IntN(5)
			if journal == nil {
				op = 0
			}
			switch op {
			case 0, 1:
				installing, clearing := propConnectSets(rng, env, keys, fmt.Sprintf("%d-%d", iter, step))
				saveDir := ""
				if rng.IntN(3) == 0 {
					saveDir = dir
				}
				journal = propConnect(t, saveDir, m, journal, env, installing, clearing, where)
			case 2:
				k := allKeys[rng.IntN(len(allKeys))]
				if rng.IntN(4) == 0 {
					env[k] = ""
				} else {
					env[k] = fmt.Sprintf("edited-%d-%d", iter, step)
				}
			case 3:
				delete(env, allKeys[rng.IntN(len(allKeys))])
			case 4:
				journal = propDisconnect(t, m, journal, env, where)
			}
		}
	}
}

func FuzzJournalSequence(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4}, "orig", "edit")
	f.Add([]byte{0, 0, 0, 4}, "", "new")
	f.Add([]byte{0, 3, 0, 4}, "pre", "")
	f.Add([]byte{5, 0, 3, 4}, "orig", "")
	f.Add([]byte{0, 5, 4}, "orig", "")
	f.Add([]byte{6, 3, 4}, "orig", "")
	f.Add([]byte{0, 2, 5, 7, 4}, "orig", "mine")
	f.Fuzz(func(t *testing.T, ops []byte, initVal, editVal string) {
		if len(ops) > 32 {
			ops = ops[:32]
		}
		if !utf8.ValidString(initVal) || !utf8.ValidString(editVal) {
			t.Skip()
		}
		keys := []string{"K0", "K1", "K2"}
		env := map[string]string{"K0": initVal}
		if len(ops) > 0 && ops[0]&0x80 != 0 {
			env["K1"] = ""
		}
		origClean := propEnvSnapshot(env)
		userTouched := false
		m := journalModel{}
		var j *Journal
		dir := ""

		for i, b := range ops {
			k := keys[int(b>>4)%len(keys)]
			where := fmt.Sprintf("op %d (%#x)", i, b)
			installing, clearing := map[string]string{}, map[string]string{}
			switch b & 7 {
			case 0, 1:
				installing[k] = map[bool]string{true: "", false: fmt.Sprintf("terma-%d", i)}[b&1 != 0]
			case 2:
				userTouched = true
				env[k] = editVal
				continue
			case 3:
				userTouched = true
				delete(env, k)
				continue
			case 4:
				if j != nil {
					j = propDisconnect(t, m, j, env, where)
					if !userTouched && !maps.Equal(env, origClean) {
						t.Fatalf("%s: clean disconnect left %#v, want %#v", where, env, origClean)
					}
				}
				continue
			case 5, 6:
				v, ok := env[k]
				if !ok {
					continue
				}
				clearing[k] = v
				if b&7 == 6 {
					installing[k] = fmt.Sprintf("terma-%d", i)
				}
			case 7:
				if dir == "" {
					dir = t.TempDir()
				}
			}
			if b&7 == 7 && j == nil {
				continue
			}
			if b&7 == 7 {
				if err := j.Save(dir); err != nil {
					t.Fatal(err)
				}
				loaded, err := LoadJournal(dir, "agent", "/cfg/prop")
				if err != nil || loaded == nil {
					t.Fatalf("%s: LoadJournal = (%+v, %v)", where, loaded, err)
				}
				j = loaded
				m.check(t, where, j)
				continue
			}
			j = propConnect(t, "", m, j, env, installing, clearing, where)
		}
	})
}
