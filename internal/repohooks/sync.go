package repohooks

import (
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
)

func Wanted(policy config.Policy, now time.Time, gitDir string) bool {
	if !policy.Validated() || policy.Expired(now) || !policy.GitHooks {
		return false
	}
	return policy.Admits(config.Repository{Origin: gitx.RepositoryFS(gitDir)})
}

func OwnHooksPath(gitDir string) bool { return HooksPathScope(gitDir) != "" }

func Sync(stateDir, terma string, policy config.Policy, now time.Time, dir string) (changed bool, err error) {
	return SyncIf(stateDir, terma, func(gitDir string) bool { return Wanted(policy, now, gitDir) }, dir)
}

func SyncIf(stateDir, terma string, wanted func(gitDir string) bool, dir string) (changed bool, err error) {
	_, gitDir, ok := gitx.LocateFS(dir)
	if !ok || !wanted(gitDir) || OwnHooksPath(gitDir) {
		return false, nil
	}
	return Install(stateDir, terma, gitDir)
}
