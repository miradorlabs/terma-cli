package harness

import (
	"maps"
	"testing"
)

type modelKey struct {
	installed *string
	restore   *string
}

type journalModel map[string]modelKey

func (m journalModel) connect(env, installing, clearing map[string]string) {
	before := maps.Clone(env)
	prior := maps.Clone(m)
	for k, c := range clearing {
		delete(env, k)
		st, tracked := prior[k]
		if tracked && st.installed != nil && c == *st.installed {
			if st.restore == nil {
				delete(m, k)
			} else {
				m[k] = modelKey{restore: st.restore}
			}
			continue
		}
		m[k] = modelKey{restore: &c}
	}
	for k, v := range installing {
		pre, present := before[k]
		st, tracked := prior[k]
		if !present && tracked && st.installed == nil && st.restore != nil {
			pre, present = *st.restore, true
		}
		restore := (*string)(nil)
		switch {
		case tracked && st.installed != nil && present && pre == *st.installed:
			restore = st.restore
		case present:
			restore = &pre
		}
		m[k] = modelKey{installed: &v, restore: restore}
		env[k] = v
	}
}

func (m journalModel) disconnect(env map[string]string) DisconnectResult {
	var res DisconnectResult
	for k, st := range m {
		cur, present := env[k]
		switch {
		case st.installed != nil && present && cur == *st.installed:
			if st.restore != nil {
				env[k] = *st.restore
				res.Restored++
			} else {
				delete(env, k)
				res.Removed++
			}
			delete(m, k)
		case st.installed == nil && !present:
			env[k] = *st.restore
			res.Restored++
			delete(m, k)
		default:
			res.Skipped = append(res.Skipped, k)
		}
	}
	return res
}

func (m journalModel) check(t *testing.T, where string, j *Journal) {
	t.Helper()
	if j == nil {
		if len(m) != 0 {
			t.Fatalf("%s: no journal, model tracks %v", where, m)
		}
		return
	}
	installed, cleared := map[string]string{}, map[string]string{}
	for k, st := range m {
		if st.installed != nil {
			installed[k] = *st.installed
			if !propPtrEqual(j.Previous[k], st.restore) {
				t.Fatalf("%s: Previous[%s]=%v, model %v", where, k, j.Previous[k], st.restore)
			}
		} else {
			cleared[k] = *st.restore
		}
	}
	if !maps.Equal(j.Installed, installed) {
		t.Fatalf("%s: Installed=%v, model %v", where, j.Installed, installed)
	}
	if !maps.Equal(j.Cleared, cleared) {
		t.Fatalf("%s: Cleared=%v, model %v", where, j.Cleared, cleared)
	}
	for k := range j.Cleared {
		if _, both := j.Installed[k]; both {
			t.Fatalf("%s: %s is both installed and cleared", where, k)
		}
	}
}

func checkNoClobber(t *testing.T, where string, j *Journal, before, after map[string]string) {
	t.Helper()
	for k, was := range before {
		inst, owned := j.Installed[k]
		if owned && was == inst {
			continue
		}
		if now, ok := after[k]; !ok || now != was {
			t.Fatalf("%s: disconnect changed %s from %q the user left to %q (present %v)", where, k, was, now, ok)
		}
	}
	for k, now := range after {
		if _, was := before[k]; was {
			continue
		}
		if restore, ok := j.Cleared[k]; !ok || restore != now {
			t.Fatalf("%s: disconnect wrote %s=%q over a key the user left deleted", where, k, now)
		}
	}
}
