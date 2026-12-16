//go:build !historyupload_qa

package history

import (
	"context"
	"time"
)

const ReviewBuild = false

type reviewMember struct {
	index, total        int
	enrollment, content string
	routes              []routeProof
	transfer            *familyTransfer
	seal                func(context.Context) (bool, error)
	final               bool
	outcome             string
}

func reviewUpload(context.Context, *routePlanner, time.Duration, func(ProgressEvent), *int) error {
	return errInventory
}

func (*holdingsGuard) guardInputs(context.Context, []string) (*inputCheck, error) { return nil, nil }
