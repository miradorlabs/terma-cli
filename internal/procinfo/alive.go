package procinfo

func Alive(pid int) bool { return processAlive(pid) }
