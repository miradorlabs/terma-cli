package delivery

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"time"

	"github.com/miradorlabs/terma-cli/internal/account/api"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type otlpSender struct {
	Endpoint    string
	APIKey      string
	ProjectID   string
	NameProject bool
	Version     string
	UserID      string
	HTTP        *http.Client
}

const (
	otlpLogsPath = "/v1/logs"
	serviceName  = "terma-cli"
	sendTimeout  = 15 * time.Second
	severityInfo = 9
	severityText = "INFO"
)

func newHTTPClient() *http.Client {
	var transport http.RoundTripper
	if t, ok := http.DefaultTransport.(*http.Transport); ok {
		transport = t.Clone()
	}
	return &http.Client{
		Timeout:   sendTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, _ []*http.Request) error {
			return fmt.Errorf("refusing to follow redirect to %s: the OTLP endpoint does not redirect log exports", req.URL.Redacted())
		},
	}
}

func (o *otlpSender) Send(ctx context.Context, events []spool.Event) ([]spool.Event, error) {
	return nil, o.send(ctx, events)
}

func (o *otlpSender) send(ctx context.Context, events []spool.Event) error {
	if o.Endpoint == "" || o.APIKey == "" {
		return fmt.Errorf("spool flush needs an OTLP endpoint and a sign-in — run `terma setup`")
	}
	body, err := o.encodeLogs(events)
	if err != nil {
		return err
	}
	gzipped := false
	if config.IsTermaOTLP(o.Endpoint) {
		body, gzipped = sendas.GzipBody(body)
	}
	client := o.HTTP
	if client == nil {
		client = newHTTPClient()
		defer client.CloseIdleConnections()
	}
	ctx, cancel := context.WithTimeout(ctx, sendTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.Endpoint+otlpLogsPath, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if gzipped {
		req.Header.Set("Content-Encoding", "gzip")
	}
	req.Header.Set("Authorization", "Bearer "+o.APIKey)
	if o.NameProject {
		req.Header.Set(sendas.ProjectHeader, o.ProjectID)
	}
	req.Header.Set("User-Agent", serviceName+"/"+o.Version)
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	answer, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if sendas.IsWebPage(resp.Header.Get("Content-Type"), answer) {
		return fmt.Errorf("HTTP %d: %w", resp.StatusCode, sendas.ErrWebPage)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		detail := bytes.TrimSpace(answer)
		if len(detail) > 512 {
			detail = detail[:512]
		}
		return &IngestError{Status: resp.StatusCode, Detail: string(detail), Reason: sendas.Reason(answer)}
	}
	return nil
}

type IngestError struct {
	Status int
	Detail string
	Reason string
}

func (e *IngestError) Error() string {
	detail := e.Detail
	switch e.Reason {
	case api.ReasonOrgNotAccessible:
		detail = "you do not have access (" + e.Reason + ")"
	case api.ReasonProjectNotFound:
		detail = "Terma could not find where to send it (" + e.Reason + ")"
	}
	return fmt.Sprintf("otlp ingest returned %d: %s", e.Status, detail)
}

func (e *IngestError) Retired() bool { return e.Reason == sendas.ReasonSignInRetired }

func (e *IngestError) KeyRefused() bool {
	return e.Status == http.StatusUnauthorized || e.Status == http.StatusForbidden
}
