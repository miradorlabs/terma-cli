package history

import (
	"net/http"
	"strings"
	"testing"
)

func TestHTTPFailureRewordsAMissingDestination(t *testing.T) {
	for body, want := range map[string]string{
		`{"code":7,"message":"project not found","details":[{"@type":"type.googleapis.com/google.rpc.ErrorInfo","reason":"PROJECT_NOT_FOUND"}]}`: "HTTP 403 PROJECT_NOT_FOUND: Terma could not find it",
		"no":                     "HTTP 403: no",
		"project not accessible": "HTTP 403: you do not have access",
		"":                       "HTTP 403 Forbidden",
	} {
		if got := formatHTTPFailure(http.StatusForbidden, []byte(body)); got != want {
			t.Errorf("%q: %q, want %q", body, got, want)
		}
	}
}

func TestPartialSuccessRewordsAMissingDestination(t *testing.T) {
	err := inspectSuccess(http.StatusOK, encodePartialSuccess(3, "organization not accessible"))
	if err == nil || !strings.HasSuffix(err.Error(), "gateway rejected 3 record(s): you do not have access") {
		t.Fatalf("partial success = %v", err)
	}
}
