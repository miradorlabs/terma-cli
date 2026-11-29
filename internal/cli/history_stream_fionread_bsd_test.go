//go:build unix && !linux

package cli

// fionreadIoctl is BSD/macOS FIONREAD (_IOR('f', 127, int)), reporting unread bytes buffered
// in a pipe read end.
const fionreadIoctl = 0x4004667f
