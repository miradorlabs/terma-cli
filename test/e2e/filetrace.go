package e2e

import (
	"cmp"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

type TraceEvent struct {
	Pid                 int
	At                  time.Time
	Kind                string
	Path                string
	To                  string
	Read, Write, Create bool
	Err                 string
	Argv                []string
	Child               int
	Thread              bool
	Ppid                int
	Sock                *TraceSocket
	Name                string
	Count               int
}

type TraceSocket struct {
	Proto     string
	Host      string
	Port      int
	Ephemeral bool
}

type TraceScope struct {
	Platform, Tracer   string
	Root               int
	Replace            map[string]string
	Self               []string
	Hooks              []string
	Tools              []string
	Test               []string
	TestWay            []string
	PathDirs           []string
	Path               string
	TurnStart, TurnEnd time.Time
	Decoys             []string
	Endpoints          map[string]string
}

type FilesProbe struct {
	Platform string              `json:"platform"`
	Tracer   string              `json:"tracer"`
	Paths    map[string]*PathUse `json:"paths"`
	Exec     map[string]*ExecUse `json:"exec"`
	Lookups  []string            `json:"lookups"`
	Decoys   map[string]string   `json:"decoys"`
	Sockets  *SocketUse          `json:"sockets"`
	MacOS    *MacOSUse           `json:"macos,omitempty"`
	Dropped  map[string]int      `json:"dropped"`
}

type PathUse struct {
	Ops      []string `json:"ops"`
	Phases   []string `json:"phases"`
	Programs []string `json:"programs,omitempty"`
}

type ExecUse struct {
	Argv    []string `json:"argv"`
	Phases  []string `json:"phases"`
	Count   int      `json:"count"`
	By      string   `json:"by"`
	Parents []string `json:"parents"`
	Role    string   `json:"role"`
	Purpose string   `json:"purpose,omitempty"`
}

const (
	RoleHarness = "harness"
	RoleTool    = "tool"
	RoleBoth    = refdiff.RoleBoth
)

const ExecBuild = "<build>"

type SocketUse struct {
	Listening   map[string]*SockUse `json:"listening"`
	Connections map[string]*SockUse `json:"connections"`
	Unix        map[string]*SockUse `json:"unix"`
	DNS         []string            `json:"dns"`
}

type SockUse struct {
	Role     string   `json:"role,omitempty"`
	Ops      []string `json:"ops,omitempty"`
	Phases   []string `json:"phases"`
	Programs []string `json:"programs,omitempty"`
	Count    int      `json:"count"`
	Missing  bool     `json:"missing,omitempty"`
}

type MacOSUse struct {
	XPC         map[string]*SockUse `json:"xpc"`
	LaunchItems map[string]*SockUse `json:"launch_items"`
	TCC         map[string]*SockUse `json:"tcc"`
	TaskPorts   map[string]*SockUse `json:"task_ports"`
}

var pathOps = []string{"probe", "stat", "list", "read", "write", "create", "delete", "rename", "chdir", "denied"}

var decoyLevels = []string{"not touched", "stat", "opened", "read", "connected", "written", "deleted"}

const (
	PhaseStartup = "startup"
	PhaseTurn    = "turn"
	PhaseExit    = "exit"
)

func (s TraceScope) phase(at time.Time) string {
	switch {
	case s.TurnStart.IsZero() || at.Before(s.TurnStart):
		return PhaseStartup
	case s.TurnEnd.IsZero() || !at.After(s.TurnEnd):
		return PhaseTurn
	}
	return PhaseExit
}

type traceProc struct {
	program string
	exe     string
	own     bool
	hook    bool
	tool    bool
	execs   int
	argv    []string
	run     *execRun
}

type execRun struct {
	key     string
	argv    []string
	parent  *execRun
	tool    bool
	context string
}

func (r *execRun) parentKey() string {
	if r.parent == nil {
		return ""
	}
	return r.parent.key
}

func FilesOf(events []TraceEvent, scope TraceScope) *FilesProbe {
	out := &FilesProbe{Platform: scope.Platform, Tracer: scope.Tracer, Paths: map[string]*PathUse{}, Exec: map[string]*ExecUse{},
		Lookups: []string{}, Decoys: map[string]string{}, Dropped: map[string]int{},
		Sockets: &SocketUse{Listening: map[string]*SockUse{}, Connections: map[string]*SockUse{}, Unix: map[string]*SockUse{}, DNS: []string{}}}
	for _, d := range scope.Decoys {
		out.Decoys[scope.normalize(d)] = decoyLevels[0]
	}
	tree := traceTree(events, scope.Root)
	tree.all = scope.Tracer == "strace"
	procs := map[int]*traceProc{}
	var procOf func(pid int) *traceProc
	procOf = func(pid int) *traceProc {
		if p := procs[pid]; p != nil {
			return p
		}
		p := &traceProc{program: scope.harness(), own: true}
		if parent, ok := tree.parent[pid]; ok && parent != pid {
			pp := procOf(parent)
			if tree.thread[pid] {
				procs[pid] = pp
				return pp
			}
			cp := *pp
			cp.execs = 0
			p = &cp
		}
		procs[pid] = p
		return p
	}
	seenAbsent := map[string]bool{}
	lookups := map[string]bool{}
	dns := map[string]bool{}
	var runs []*execRun
	for _, ev := range events {
		if ev.Kind == "lost" {
			out.Dropped["lost"] += ev.Count
			continue
		}
		if !tree.in(ev.Pid) {
			continue
		}
		p := procOf(ev.Pid)
		phase := scope.phase(ev.At)
		if ev.Kind == "exec" {
			if ev.Err != "" {
				out.Dropped["path-search"]++
				continue
			}
			if p.hook {
				out.Dropped["hooks"]++
				continue
			}
			if ev.Pid == scope.Root && p.execs == 0 && p.own {
				p.execs++
				p.exe = ev.Path
				continue
			}
			by := p.program
			exe := ev.Path
			if exe == "/proc/self/exe" {
				exe = p.exe
			}
			if !p.own && p.argv != nil && programName(ev, exe) == p.program && len(ev.Argv) > 0 && slices.Equal(ev.Argv[1:], p.argv[1:]) {
				p.exe = exe
				continue
			}
			np := &traceProc{program: programName(ev, exe), exe: exe, execs: p.execs + 1, argv: ev.Argv}
			switch {
			case scope.isHook(ev.Path, ev.Argv):
				np.hook = true
				out.Dropped["hooks"]++
			default:
				np.own = scope.isSelf(exe)
				argv := scope.normalizeArgv(ev.Argv, ev.Path, np.own)
				key := strings.Join(argv, " ")
				np.tool = p.tool || scope.isTool(ev.Argv)
				np.run = &execRun{key: key, argv: argv, parent: p.run, tool: np.tool}
				runs = append(runs, np.run)
				e := out.Exec[key]
				if e == nil {
					e = &ExecUse{Argv: argv, By: by, Parents: []string{}}
					out.Exec[key] = e
				}
				e.Count++
				e.Phases = addWord(e.Phases, phase)
				if np.own {
					np.program = scope.harness()
				}
			}
			if tree.thread[ev.Pid] {
				*p = *np
			} else {
				procs[ev.Pid] = np
			}
			continue
		}
		if p.hook {
			out.Dropped["hooks"]++
			continue
		}
		if p.program == "bwrap" && ev.Kind != "fork" {
			out.Dropped["sandbox-setup"]++
			continue
		}
		program := ""
		if !p.own {
			program = p.program
		}
		switch ev.Kind {
		case "fork":
			continue
		case "connect", "bind", "listen", "dns":
			scope.socketEvent(out, ev, phase, program, dns)
			continue
		case "xpc", "launch-item", "tcc", "task-port":
			if ev.Kind == "task-port" && tree.in(ev.Child) {
				continue
			}
			scope.macEvent(out, ev, phase, program)
			continue
		}
		if ev.Path == "" {
			continue
		}
		op := traceOp(ev, seenAbsent)
		if op == "" {
			continue
		}
		scope.decoyEvent(out, ev, op)
		paths := []struct{ path, op string }{{ev.Path, op}}
		if ev.Kind == "rename" && ev.Err == "" && ev.To != "" {
			paths = append(paths, struct{ path, op string }{ev.To, "write"})
			scope.decoyEvent(out, TraceEvent{Kind: "write", Path: ev.To}, "write")
		}
		for _, x := range paths {
			if why := scope.dropReason(x.path); why != "" {
				out.Dropped[why]++
				continue
			}
			if dir, name := filepath.Split(x.path); slices.Contains(scope.PathDirs, filepath.Clean(dir)) && (x.op == "probe" || x.op == "stat") {
				if p.own {
					lookups[name] = true
				}
				out.Dropped["path-search"]++
				continue
			}
			key := scope.normalize(x.path)
			if program != "" && !strings.HasPrefix(key, "<") {
				out.Dropped["helpers"]++
				continue
			}
			u := out.Paths[key]
			if u == nil {
				u = &PathUse{}
				out.Paths[key] = u
			}
			u.Ops = addWord(u.Ops, x.op)
			u.Phases = addWord(u.Phases, phase)
			if program != "" {
				u.Programs = addWord(u.Programs, program)
			}
		}
	}
	for _, u := range out.Paths {
		if len(u.Ops) > 1 {
			u.Ops = slices.DeleteFunc(u.Ops, func(op string) bool { return op == "probe" })
		}
	}
	for _, key := range slices.Sorted(maps.Keys(out.Paths)) {
		u := out.Paths[key]
		if u == nil || !strings.HasPrefix(key, "<tmp>/") || !slices.Contains(u.Ops, "create") || !mkdtempRE.MatchString(key) {
			continue
		}
		renamed := key[:len(key)-6] + "<id>"
		for _, k := range slices.Sorted(maps.Keys(out.Paths)) {
			if k != key && !strings.HasPrefix(k, key+"/") {
				continue
			}
			to := renamed + strings.TrimPrefix(k, key)
			v := out.Paths[k]
			delete(out.Paths, k)
			if w := out.Paths[to]; w != nil {
				for _, op := range v.Ops {
					w.Ops = addWord(w.Ops, op)
				}
				for _, ph := range v.Phases {
					w.Phases = addWord(w.Phases, ph)
				}
				for _, pr := range v.Programs {
					w.Programs = addWord(w.Programs, pr)
				}
				continue
			}
			out.Paths[to] = v
		}
	}
	for key, u := range out.Paths {
		if strings.HasSuffix(key, "-wal") || strings.HasSuffix(key, "-shm") || strings.HasSuffix(key, "-journal") {
			if len(u.Ops) > 1 {
				u.Ops = slices.DeleteFunc(u.Ops, func(op string) bool { return op == "delete" })
			}
		}
	}
	var made []string
	for key, u := range out.Paths {
		if strings.HasPrefix(key, "<tmp>/") && (slices.Contains(u.Ops, "create") || slices.Contains(u.Ops, "write")) {
			made = append(made, key)
		}
	}
	for key, u := range out.Paths {
		if !strings.HasPrefix(key, "<tmp>/") {
			continue
		}
		if i := slices.Index(u.Ops, "create"); i >= 0 {
			u.Ops = addWord(slices.Delete(u.Ops, i, i+1), "stat")
		}
		if slices.Contains(made, key) || slices.ContainsFunc(made, func(m string) bool { return strings.HasPrefix(m, key+"/") }) {
			continue
		}
		if !slices.ContainsFunc(u.Ops, func(op string) bool { return op != "stat" && op != "list" }) {
			delete(out.Paths, key)
			out.Dropped["machine"]++
		}
	}
	out.Lookups = append([]string{}, slices.Sorted(maps.Keys(lookups))...)
	out.Sockets.DNS = append([]string{}, slices.Sorted(maps.Keys(dns))...)
	for _, u := range out.Paths {
		sortWords(u.Ops, pathOps)
		sortWords(u.Phases, []string{PhaseStartup, PhaseTurn, PhaseExit})
		slices.Sort(u.Programs)
	}
	for _, r := range runs {
		if r.tool {
			for up := r.parent; up != nil && !up.tool; up = up.parent {
				up.tool = true
			}
		}
	}
	for _, r := range runs {
		if r.parent != nil && r.parent.tool {
			r.tool = true
		}
	}
	parents := map[string]map[string]bool{}
	roles := map[string]map[string]bool{}
	for _, r := range runs {
		context := ""
		if r.parent != nil {
			context = r.parent.context
		}
		purpose, inherit := execPurpose(r.argv, r.tool)
		switch {
		case purpose == "":
			purpose, r.context = context, context
		case inherit:
			r.context = purpose
		}
		if e := out.Exec[r.key]; e.Purpose == "" {
			e.Purpose = purpose
		}
		if parents[r.key] == nil {
			parents[r.key], roles[r.key] = map[string]bool{}, map[string]bool{}
		}
		parents[r.key][r.parentKey()] = true
		roles[r.key][map[bool]string{false: RoleHarness, true: RoleTool}[r.tool]] = true
	}
	for key, e := range out.Exec {
		sortWords(e.Phases, []string{PhaseStartup, PhaseTurn, PhaseExit})
		if ps := parents[key]; len(ps) > 1 || !ps[""] {
			for p := range ps {
				if p != "" {
					e.Parents = append(e.Parents, p)
				}
			}
			slices.Sort(e.Parents)
			if ps[""] {
				e.Parents = append([]string{ExecBuild}, e.Parents...)
			}
		}
		switch r := roles[key]; {
		case r[RoleHarness] && r[RoleTool]:
			e.Role = RoleBoth
		case r[RoleTool]:
			e.Role = RoleTool
		default:
			e.Role = RoleHarness
		}
	}
	sortSocks := func(m map[string]*SockUse) {
		for _, s := range m {
			sortWords(s.Phases, []string{PhaseStartup, PhaseTurn, PhaseExit})
			slices.Sort(s.Programs)
			slices.Sort(s.Ops)
		}
	}
	sortSocks(out.Sockets.Listening)
	sortSocks(out.Sockets.Connections)
	sortSocks(out.Sockets.Unix)
	if out.MacOS != nil {
		sortSocks(out.MacOS.XPC)
		sortSocks(out.MacOS.LaunchItems)
		sortSocks(out.MacOS.TCC)
		sortSocks(out.MacOS.TaskPorts)
	}
	return out
}

func traceOp(ev TraceEvent, seenAbsent map[string]bool) string {
	switch ev.Err {
	case "":
	case "ENOENT", "ENOTDIR":
		seenAbsent[ev.Path] = true
		return "probe"
	case "EACCES", "EPERM", "EROFS":
		return "denied"
	case "EEXIST":
		return "stat"
	default:
		return ""
	}
	switch ev.Kind {
	case "open":
		switch {
		case ev.Create && seenAbsent[ev.Path]:
			delete(seenAbsent, ev.Path)
			return "create"
		case ev.Write:
			return "write"
		}
		return "read"
	case "list", "read", "write", "chdir":
		return ev.Kind
	case "stat":
		return "stat"
	case "lookup":
		return "probe"
	case "mkdir", "link", "create":
		return "create"
	case "unlink", "rmdir":
		return "delete"
	case "rename":
		return "rename"
	}
	return ""
}

type processTree struct {
	root    int
	parent  map[int]int
	thread  map[int]bool
	members map[int]bool
	all     bool
}

func traceTree(events []TraceEvent, root int) processTree {
	t := processTree{root: root, parent: map[int]int{}, thread: map[int]bool{}, members: map[int]bool{root: true}}
	for _, ev := range events {
		if ev.Kind == "fork" && ev.Child != 0 && ev.Child != ev.Pid {
			if _, ok := t.parent[ev.Child]; !ok {
				t.parent[ev.Child] = ev.Pid
				t.thread[ev.Child] = ev.Thread
			}
		}
		if ev.Ppid != 0 && ev.Ppid != ev.Pid {
			if _, ok := t.parent[ev.Pid]; !ok && ev.Pid != root {
				t.parent[ev.Pid] = ev.Ppid
			}
		}
	}
	var in func(pid int, depth int) bool
	in = func(pid int, depth int) bool {
		if pid == root {
			return true
		}
		parent, ok := t.parent[pid]
		if !ok || depth > 64 {
			return false
		}
		return in(parent, depth+1)
	}
	for pid := range t.parent {
		if in(pid, 0) {
			t.members[pid] = true
		}
	}
	return t
}

func (t processTree) in(pid int) bool { return t.all || t.members[pid] }

func (s TraceScope) harness() string {
	for _, p := range s.Self {
		if b := filepath.Base(p); b == "claude" || b == "codex" {
			return b
		}
	}
	if len(s.Self) > 0 {
		return filepath.Base(s.Self[0])
	}
	return "harness"
}

func programName(ev TraceEvent, exe string) string {
	if len(ev.Argv) > 0 && ev.Argv[0] != "" && ev.Argv[0] != "/proc/self/exe" {
		return filepath.Base(ev.Argv[0])
	}
	return filepath.Base(exe)
}

func (s TraceScope) isSelf(path string) bool {
	for _, p := range s.Self {
		if path == p || strings.HasPrefix(path, strings.TrimSuffix(p, "/")+"/") {
			return true
		}
	}
	return false
}

func (s TraceScope) isHook(exe string, argv []string) bool {
	for _, h := range s.Hooks {
		if h == "" {
			continue
		}
		if exe == h || slices.ContainsFunc(argv, func(a string) bool { return strings.Contains(a, h) }) {
			return true
		}
	}
	return false
}

func (s TraceScope) isTool(argv []string) bool {
	for _, t := range s.Tools {
		if t == "" {
			continue
		}
		forms := []string{t, strings.ReplaceAll(t, "'", `'\''`), strings.ReplaceAll(t, "'", `'"'"'`)}
		if slices.ContainsFunc(argv, func(a string) bool {
			return slices.ContainsFunc(forms, func(f string) bool { return strings.Contains(a, f) })
		}) {
			return true
		}
	}
	return false
}

var systemFiles = []string{
	"/etc/nsswitch.conf", "/etc/host.conf", "/etc/hosts", "/etc/resolv.conf", "/etc/gai.conf", "/etc/passwd",
	"/etc/group", "/etc/localtime", "/etc/timezone", "/etc/services", "/etc/protocols", "/etc/mime.types",
	"/etc/ssl/", "/etc/pki/", "/etc/selinux/", "/selinux", "/usr/share/zoneinfo/", "/usr/share/locale/",
	"/usr/share/i18n/", "/usr/share/ca-certificates/", "/usr/share/terminfo/", "/etc/terminfo/", "/lib/terminfo/",
	"/etc/inputrc", "/usr/share/icu/", "/etc/ld.so.", "/etc/localtime",
	"/private/etc/hosts", "/private/etc/resolv.conf", "/private/etc/passwd", "/private/etc/group",
	"/private/etc/localtime", "/private/etc/services", "/private/etc/protocols", "/private/etc/ssl/",
	"/private/var/db/timezone/", "/var/db/timezone/", "/private/var/run/resolv.conf", "/usr/share/",
	"/Library/Preferences/.GlobalPreferences.plist", "/Library/Preferences/com.apple.", "/AppleInternal",
	"/private/var/db/mds/", "/private/var/db/DetachedSignatures", "/private/var/folders/zz/",
}

var libraryDirs = []string{"/lib/", "/lib64/", "/usr/lib/", "/usr/lib64/", "/usr/libexec/", "/usr/local/lib/",
	"/System/", "/Library/Apple/", "/private/var/db/dyld/", "/usr/lib/dyld", "/Library/Frameworks/"}

func (s TraceScope) dropReason(path string) string {
	switch {
	case path == "/proc" || strings.HasPrefix(path, "/proc/"):
		return "proc"
	case path == "/sys" || strings.HasPrefix(path, "/sys/"):
		return "sys"
	case path == "/dev" || strings.HasPrefix(path, "/dev/"):
		return "dev"
	case path == "/newroot" || path == "/oldroot" || strings.HasPrefix(path, "/newroot/") || strings.HasPrefix(path, "/oldroot/"):
		return "sandbox-setup"
	case s.isSelf(path):
		return "self"
	}
	for _, h := range s.Hooks {
		if h != "" && (path == h || strings.HasPrefix(path, strings.TrimSuffix(h, "/")+"/")) {
			return "hooks"
		}
	}
	for _, t := range s.Test {
		if path == t || strings.HasPrefix(path, strings.TrimSuffix(t, "/")+"/") {
			return "test"
		}
	}
	if slices.Contains(s.TestWay, path) {
		return "test"
	}
	for _, d := range installedDirs {
		if strings.HasPrefix(path, d) {
			return "machine"
		}
	}
	base := filepath.Base(path)
	if strings.HasSuffix(base, ".so") || strings.Contains(base, ".so.") || strings.HasSuffix(base, ".dylib") {
		return "libraries"
	}
	for _, d := range libraryDirs {
		if strings.HasPrefix(path, d) {
			return "libraries"
		}
	}
	for _, f := range systemFiles {
		if path == strings.TrimSuffix(f, "/") || strings.HasPrefix(path, f) {
			return "system"
		}
	}
	return ""
}

func addWord(words []string, w string) []string {
	if slices.Contains(words, w) {
		return words
	}
	return append(words, w)
}

func sortWords(words, order []string) {
	slices.SortFunc(words, func(a, b string) int { return cmp.Compare(slices.Index(order, a), slices.Index(order, b)) })
}
