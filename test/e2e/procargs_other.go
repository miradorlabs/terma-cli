//go:build !darwin

package e2e

import "errors"

func procArgs(int) (argv, env []string, err error) {
	return nil, nil, errors.New("procargs2: macOS only")
}
