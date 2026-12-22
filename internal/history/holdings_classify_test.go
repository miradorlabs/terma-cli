package history

import (
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/account/api"
)

func TestHoldingsTruncatedResponseBodyIsOffline(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
		want holdingsFailure
	}{
		{"body cut mid-json", fmt.Errorf("decode holdings: %w", io.ErrUnexpectedEOF), holdingsOffline},
		{"body cut before any byte", fmt.Errorf("decode holdings: %w", io.EOF), holdingsOffline},
		{"sign-in temporarily unavailable", fmt.Errorf("holdings: %w", api.ErrSignInUnavailable), holdingsOffline},
		{"server 500", &api.Error{StatusCode: 500}, holdingsFailFast},
		{"plain", errors.New("bad holdings response"), holdingsFailFast},
	} {
		if got, _ := classifyHoldingsError(tc.err); got != tc.want {
			t.Errorf("%s: class %d, want %d", tc.name, got, tc.want)
		}
	}
}
