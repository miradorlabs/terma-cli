package globalmode

func (m Machine) syncCoach() {
	if m.CoachGuide != nil {
		m.CoachGuide()
	}
}
