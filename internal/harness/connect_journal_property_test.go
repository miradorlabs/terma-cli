package harness

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"testing"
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

func TestJournalCleanConnectReconnectDisconnectRestoresExactEnvProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x4a4f5552, 0x0123456789abcdef))
	installKeys := []string{"K0", "K1", "K2", "K3", "K4"}
	conflictKeys := []string{"C0", "C1", "C2"}
	allKeys := slices.Concat(installKeys, conflictKeys, []string{"UNTOUCHED"})
	dir := t.TempDir()

	for iter := range 200 {
		origEnv := propRandomEnv(rng, allKeys)
		env := propEnvSnapshot(origEnv)
		cfgPath := fmt.Sprintf("/cfg/clean-%d.json", iter)
		var journal *Journal

		reconnects := 1 + rng.IntN(4)
		for round := range reconnects {
			installing := map[string]string{}
			for _, k := range installKeys {
				if rng.IntN(3) == 0 {
					continue
				}
				if rng.IntN(5) == 0 {
					installing[k] = ""
				} else {
					installing[k] = fmt.Sprintf("terma-%d-%d-%s", iter, round, k)
				}
			}
			cleared := map[string]string{}
			for _, ck := range conflictKeys {
				if v, ok := env[ck]; ok && rng.IntN(2) == 0 {
					cleared[ck] = v
					delete(env, ck)
				}
			}
			journal = NewJournal("agent", cfgPath, env, installing, cleared, nil, journal)
			maps.Copy(env, installing)

			if iter < 20 && round%2 == 0 {
				if err := journal.Save(dir); err != nil {
					t.Fatalf("iter %d round %d: Save: %v", iter, round, err)
				}
				loaded, err := LoadJournal(dir, "agent", cfgPath)
				if err != nil || loaded == nil {
					t.Fatalf("iter %d round %d: LoadJournal = (%+v, %v)", iter, round, loaded, err)
				}
				journal = loaded
			}
			for k := range journal.Installed {
				wantOrig, existed := origEnv[k]
				var wantPtr *string
				if existed {
					wantPtr = &wantOrig
				}
				if !propPtrEqual(journal.Previous[k], wantPtr) {
					t.Fatalf("iter %d round %d key %s: Previous=%v, want %v", iter, round, k, journal.Previous[k], wantPtr)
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
			t.Fatalf("iter %d: clean disconnect left non-empty remaining journal %+v", iter, remaining)
		}
		if iter < 20 {
			if err := DeleteJournal(dir, "agent", cfgPath); err != nil {
				t.Fatalf("iter %d: DeleteJournal: %v", iter, err)
			}
		}
	}
}

func TestJournalUserEditsAndDeletesNeverClobberedProperty(t *testing.T) {
	t.Parallel()
	rng := rand.New(rand.NewPCG(0x55534552, 0xfedcba9876543210))
	installKeys := []string{"A", "B", "C", "D", "E"}
	conflictKeys := []string{"X", "Y"}
	allKeys := slices.Concat(installKeys, conflictKeys, []string{"KEEP"})

	for iter := range 250 {
		origEnv := propRandomEnv(rng, allKeys)
		env := propEnvSnapshot(origEnv)
		var journal *Journal

		expectedPrev := map[string]*string{}
		expectedCleared := map[string]string{}

		steps := 1 + rng.IntN(12)
		for step := range steps {
			op := rng.IntN(5)
			if journal == nil {
				op = 0
			}
			switch op {
			case 0, 1:
				installing := map[string]string{}
				for _, k := range installKeys {
					if rng.IntN(2) == 0 {
						continue
					}
					if rng.IntN(5) == 0 {
						installing[k] = ""
					} else {
						installing[k] = fmt.Sprintf("terma-%d-%d-%s", iter, step, k)
					}
				}
				cleared := map[string]string{}
				for _, ck := range conflictKeys {
					if v, ok := env[ck]; ok && rng.IntN(2) == 0 {
						cleared[ck] = v
						delete(env, ck)
					}
				}
				for k := range installing {
					if journal != nil {
						if prevInst, owned := journal.Installed[k]; owned {
							cur, present := env[k]
							if present && cur == prevInst {
								continue
							}
							if present {
								v := cur
								expectedPrev[k] = &v
							} else {
								expectedPrev[k] = nil
							}
							continue
						}
					}
					if cur, present := env[k]; present {
						v := cur
						expectedPrev[k] = &v
					} else {
						expectedPrev[k] = nil
					}
				}
				maps.Copy(expectedCleared, cleared)
				journal = NewJournal("agent", "/cfg/prop", env, installing, cleared, nil, journal)
				maps.Copy(env, installing)

				for k := range journal.Installed {
					if !propPtrEqual(journal.Previous[k], expectedPrev[k]) {
						t.Fatalf("iter %d step %d key %s: Previous=%v, oracle=%v", iter, step, k, journal.Previous[k], expectedPrev[k])
					}
				}
				if !maps.Equal(journal.Cleared, expectedCleared) {
					t.Fatalf("iter %d step %d: Cleared=%v, oracle=%v", iter, step, journal.Cleared, expectedCleared)
				}
			case 2:
				k := allKeys[rng.IntN(len(allKeys))]
				if rng.IntN(4) == 0 {
					env[k] = ""
				} else {
					env[k] = fmt.Sprintf("edited-%d-%d", iter, step)
				}
			case 3:
				k := allKeys[rng.IntN(len(allKeys))]
				delete(env, k)
			case 4:
				beforeDisconnect := propEnvSnapshot(env)
				res, remaining := journal.Apply(env)

				wantEnv := propEnvSnapshot(beforeDisconnect)
				wantSkipped := map[string]bool{}
				wantRestored, wantRemoved := 0, 0
				for k, inst := range journal.Installed {
					cur, present := beforeDisconnect[k]
					if !present || cur != inst {
						wantSkipped[k] = true
						if remaining.Installed[k] != inst || !propPtrEqual(remaining.Previous[k], journal.Previous[k]) {
							t.Fatalf("iter %d step %d: skipped installed key %s missing from remaining", iter, step, k)
						}
						continue
					}
					if _, still := remaining.Installed[k]; still {
						t.Fatalf("iter %d step %d: restored/removed key %s stayed in remaining", iter, step, k)
					}
					if prev := journal.Previous[k]; prev != nil {
						wantEnv[k] = *prev
						wantRestored++
					} else {
						delete(wantEnv, k)
						wantRemoved++
					}
				}
				for k, val := range journal.Cleared {
					if _, taken := wantEnv[k]; !taken {
						wantEnv[k] = val
						wantRestored++
						if _, still := remaining.Cleared[k]; still {
							t.Fatalf("iter %d step %d: restored cleared key %s stayed in remaining", iter, step, k)
						}
					} else {
						wantSkipped[k] = true
						if remaining.Cleared[k] != val {
							t.Fatalf("iter %d step %d: skipped cleared key %s missing from remaining", iter, step, k)
						}
					}
				}
				if !maps.Equal(env, wantEnv) {
					t.Fatalf("iter %d step %d: env after Apply=%#v, want %#v", iter, step, env, wantEnv)
				}
				if res.Restored != wantRestored || res.Removed != wantRemoved || len(res.Skipped) != len(wantSkipped) {
					t.Fatalf("iter %d step %d: result=%+v, want restored=%d removed=%d skipped=%d", iter, step, res, wantRestored, wantRemoved, len(wantSkipped))
				}
				for _, sk := range res.Skipped {
					if !wantSkipped[sk] {
						t.Fatalf("iter %d step %d: unexpected skipped key %q", iter, step, sk)
					}
				}
				if remaining.Empty() {
					journal = nil
					expectedPrev = map[string]*string{}
					expectedCleared = map[string]string{}
				} else {
					journal = remaining
					nextPrev := map[string]*string{}
					for k := range remaining.Installed {
						nextPrev[k] = CloneString(remaining.Previous[k])
					}
					expectedPrev = nextPrev
					expectedCleared = propEnvSnapshot(remaining.Cleared)
				}
			}
		}
	}
}

func FuzzJournalSequence(f *testing.F) {
	f.Add([]byte{0, 1, 2, 3, 4}, "orig", "edit")
	f.Add([]byte{0, 0, 0, 4}, "", "new")
	f.Add([]byte{0, 3, 0, 4}, "pre", "")
	f.Fuzz(func(t *testing.T, ops []byte, initVal, editVal string) {
		if len(ops) > 32 {
			ops = ops[:32]
		}
		keys := []string{"K0", "K1", "K2"}
		env := map[string]string{"K0": initVal}
		if len(ops) > 0 && ops[0]&1 != 0 {
			env["K1"] = ""
		}
		origClean := propEnvSnapshot(env)
		userTouched := false
		var j *Journal

		for i, b := range ops {
			k := keys[int(b>>4)%len(keys)]
			switch b & 3 {
			case 0:
				val := fmt.Sprintf("terma-%d", i)
				if b&4 != 0 {
					val = ""
				}
				installing := map[string]string{k: val}
				j = NewJournal("agent", "/cfg/fuzz", env, installing, nil, nil, j)
				maps.Copy(env, installing)
			case 1:
				userTouched = true
				env[k] = editVal
			case 2:
				userTouched = true
				delete(env, k)
			case 3:
				if j == nil {
					continue
				}
				before := propEnvSnapshot(env)
				_, rem := j.Apply(env)
				for key, inst := range j.Installed {
					cur, present := before[key]
					if !present || cur != inst {
						afterCur, afterPresent := env[key]
						if afterPresent != present || afterCur != cur {
							t.Fatalf("Disconnect clobbered user-modified key %s", key)
						}
					}
				}
				if !userTouched && !maps.Equal(env, origClean) {
					t.Fatalf("clean Connect->Disconnect failed to restore orig=%#v got=%#v", origClean, env)
				}
				if rem.Empty() {
					j = nil
				} else {
					j = rem
				}
			}
		}
	})
}
