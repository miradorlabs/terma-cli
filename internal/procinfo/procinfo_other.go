//go:build !darwin && !linux && !windows

package procinfo

func parentOf(int) (int, bool) { return 0, false }

const Supported = false

func findSender(conn, int) (int, bool) { return 0, false }

func commandOf(int) string { return "" }

func executableOf(int) (Executable, bool) { return Executable{}, false }
