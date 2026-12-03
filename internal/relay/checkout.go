package relay

import (
	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

var checkoutSafeKeys = []string{
	semconv.VCSRepositoryURLFullKey, semconv.VCSRepositoryNameKey, semconv.VCSOwnerNameKey, semconv.VCSProviderNameKey,
	semconv.VCSRefHeadNameKey, semconv.VCSRefHeadTypeKey, semconv.TermaRepositoryWorktreeLinkedKey,
}

var checkoutContentKeys = []string{
	semconv.TermaRepositoryRootKey, semconv.TermaWorkingDirectoryKey, semconv.TermaRepositoryWorktreeNameKey,
	semconv.TermaHomeDirectoryKey,
}

func stampCheckout(p *part, ran claim.Claim, toolContent bool, homeDir string) {
	for _, key := range checkoutSafeKeys {
		unstamp(p, key)
	}
	for _, key := range checkoutContentKeys {
		unstamp(p, key)
	}
	if ran.Remote != "" {
		stamp(p, semconv.VCSRepositoryURLFullKey, ran.Remote)
	}
	if o, ok := gitx.ParseOrigin(ran.Repository.Origin); ok {
		stamp(p, semconv.VCSOwnerNameKey, o.Owner)
		stamp(p, semconv.VCSRepositoryNameKey, o.Name)
		if o.Provider != "" {
			stamp(p, semconv.VCSProviderNameKey, o.Provider)
		}
	}
	if ran.Branch != "" {
		stamp(p, semconv.VCSRefHeadNameKey, ran.Branch)
		stamp(p, semconv.VCSRefHeadTypeKey, semconv.VCSRefHeadTypeBranch)
	}
	if ran.Root != "" {
		stampValue(p, semconv.TermaRepositoryWorktreeLinkedKey,
			&commonpb.AnyValue{Value: &commonpb.AnyValue_BoolValue{BoolValue: ran.Worktree != ""}})
	}
	if !toolContent {
		return
	}
	for key, value := range map[string]string{
		semconv.TermaRepositoryRootKey:         ran.Root,
		semconv.TermaWorkingDirectoryKey:       ran.Cwd,
		semconv.TermaRepositoryWorktreeNameKey: ran.Worktree,
		semconv.TermaHomeDirectoryKey:          homeDir,
	} {
		if value != "" {
			stamp(p, key, value)
		}
	}
}

func stampParent(p *part, ran claim.Claim) {
	unstamp(p, semconv.TermaSessionParentIDKey)
	if ran.Parent != "" {
		stamp(p, semconv.TermaSessionParentIDKey, ran.Parent)
	}
}
