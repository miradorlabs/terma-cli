package codex

type turnFields struct {
	Cwd            string `json:"cwd"`
	ThreadSettings struct {
		Cwd             string `json:"cwd"`
		ModelProviderID string `json:"model_provider_id"`
	} `json:"thread_settings"`
}

type turnState struct {
	Cwd      string `json:"cwd,omitempty"`
	Admitted bool   `json:"admitted,omitempty"`
}

func (s *turnState) track(admits func(string) bool, typ, payloadType string, f turnFields) (withheld bool) {
	switch {
	case typ == "session_meta":
		s.Cwd = f.Cwd
	case typ == "event_msg" && payloadType == "thread_settings_applied" && f.ThreadSettings.Cwd != "":
		s.Cwd = f.ThreadSettings.Cwd
		s.Admitted = admits(s.Cwd)
		return !s.Admitted
	case typ == "turn_context", typ == "event_msg" && (payloadType == "task_started" || payloadType == "turn_started"):
		if typ == "turn_context" && f.Cwd != "" {
			s.Cwd = f.Cwd
		}
		s.Admitted = admits(s.Cwd)
		return !s.Admitted
	}
	return false
}

func (s *turnState) recheck(admits func(string) bool) (withheld bool) {
	if s.Admitted {
		s.Admitted = admits(s.Cwd)
		return !s.Admitted
	}
	return false
}
