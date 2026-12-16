//go:build !historyupload_qa

package history

import (
	"context"
	"time"
)

const ReviewBuild = false

type noticePump struct{}

func reviewUpload(context.Context, *routePlanner, time.Duration, func(ProgressEvent), *int) error {
	return errInventory
}
