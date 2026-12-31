package delivery

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type limitedIngest struct {
	srv      *httptest.Server
	names    []string
	sizes    []int
	refused  int
	lastText string
}

func newLimitedIngest(t *testing.T) *limitedIngest {
	in := &limitedIngest{}
	in.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		if len(body) > 4<<20 {
			in.refused++
			http.Error(w, "failed to read request body", http.StatusBadRequest)
			return
		}
		in.sizes = append(in.sizes, len(body))
		var got struct {
			ResourceLogs []struct {
				ScopeLogs []struct {
					LogRecords []struct {
						Attributes []struct {
							Key   string
							Value struct{ StringValue string }
						}
					}
				}
			}
		}
		if err := json.Unmarshal(body, &got); err != nil {
			t.Error(err)
			return
		}
		for _, rec := range got.ResourceLogs[0].ScopeLogs[0].LogRecords {
			for _, a := range rec.Attributes {
				if a.Key == semconv.TermaMessageTextKey {
					in.lastText = a.Value.StringValue
				}
				if a.Key == semconv.SessionIDKey {
					in.names = append(in.names, a.Value.StringValue)
				}
			}
		}
	}))
	t.Cleanup(in.srv.Close)
	return in
}

func (m *routedMachine) queueTexts(texts ...string) (sessions []string) {
	enrolled := m.createState(config.DefaultProfile, aliceLane, []routing.Project{personalProject()}, nil)
	for i, text := range texts {
		e := routedEvent(aliceLane, config.DefaultProfile, enrolled["project-personal"], "", semconv.TermaAssistantMessageEvent)
		e.SessionID, e.Attrs[semconv.TermaMessageTextKey] = strconv.Itoa(i), text
		m.queueRaw(e)
		sessions = append(sessions, e.SessionID)
	}
	return sessions
}

func (m *routedMachine) flushTo(url string) Result {
	r := m.router(&fakeSignIn{account: aliceLane, token: "tok"})
	r.Consent = func(string, hookrun.Consent) bool { return true }
	return r.Flush(m.t.Context(), m.spool, &config.Config{OTLPURL: url, ProfileName: config.DefaultProfile}, false, 0)
}

func TestMarkupIsSentAtItsOwnSize(t *testing.T) {
	t.Parallel()
	m, in := newRoutedMachine(t), newLimitedIngest(t)
	html := strings.Repeat("<b>&</b>", 2<<10)
	sessions := m.queueTexts(slices.Repeat([]string{html}, 200)...)
	res := m.flushTo(in.srv.URL)
	if res.Err != nil || !slices.Equal(in.names, sessions) || len(in.sizes) != 1 || in.lastText != html {
		t.Fatalf("sent %d of %d in requests of %v bytes, %d refused: %v", len(in.names), len(sessions), in.sizes, in.refused, res.Err)
	}
}

func TestABatchStaysUnderTheServersLimit(t *testing.T) {
	t.Parallel()
	m, in := newRoutedMachine(t), newLimitedIngest(t)
	sessions := m.queueTexts(slices.Repeat([]string{strings.Repeat("\"\\", 12<<10)}, 300)...)
	res := m.flushTo(in.srv.URL)
	if res.Err != nil || in.refused != 0 || !slices.Equal(in.names, sessions) || m.pending() != 0 || len(in.sizes) != 4 {
		t.Fatalf("sent %d of %d in requests of %v bytes, %d refused, %d left: %v", len(in.names), len(sessions), in.sizes, in.refused, m.pending(), res.Err)
	}
}

func TestAnEventOverTheLimitTravelsWithItsNeighbours(t *testing.T) {
	t.Parallel()
	m, in := newRoutedMachine(t), newLimitedIngest(t)
	m.queueTexts(strings.Repeat("x", 5<<20), "a", "b")
	res := m.flushTo(in.srv.URL)
	if in.refused != 1 || len(in.names) != 0 || res.Failed != 3 || m.pending() != 3 {
		t.Fatalf("%d refused, sent %v, %d kept; want the large event refused together with both others", in.refused, in.names, m.pending())
	}
}
