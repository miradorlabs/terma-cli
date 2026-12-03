//go:build !windows

package config

import "os"

func Rename(from, to string) error { return os.Rename(from, to) }

func Remove(path string) error { return os.Remove(path) }
