//go:build !linux && !darwin

package history

func newTreeWatch() treeWatch { return nil }
