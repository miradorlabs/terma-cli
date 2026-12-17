package muse

func (Agent) CoachUnsupported() string {
	return "Muse Code's hooks get no session input and pass no output to the model, so the Terma coach cannot run there"
}
