//go:build !historyupload_qa

package cli

import "errors"

func (*App) checkHistoryFixture() error {
	return errors.New("history fixture unavailable in this build")
}
func (*App) EnableHistoryFixture(func() string) error {
	return errors.New("history fixture unavailable in this build")
}
