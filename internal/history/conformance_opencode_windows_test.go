//go:build windows

package history

func openCodeConfUnsupported(e *confEnv) {
	e.t.Skip("opencode history is not read on Windows")
}

func openCodeConformanceDriver() conformanceDriver {
	return conformanceDriver{
		caps:  openCodeConformanceCaps(),
		calls: openCodeConformanceCalls(),
		session: func(e *confEnv, _, _ string) confSession {
			openCodeConfUnsupported(e)
			return confSession{}
		},
		fork: func(e *confEnv, _ string) confFork {
			openCodeConfUnsupported(e)
			return confFork{}
		},
		subagent: func(e *confEnv, _ string) confSubagent {
			openCodeConfUnsupported(e)
			return confSubagent{}
		},
		split: func(e *confEnv, _ string) confSplit {
			openCodeConfUnsupported(e)
			return confSplit{}
		},
		edits: func(e *confEnv, _ string, _ []string) string {
			openCodeConfUnsupported(e)
			return ""
		},
	}
}
