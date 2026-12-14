package history

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

func twoReviewProjects(t *testing.T, c *reviewCapture) (Options, *stubHistorySource) {
	t.Helper()
	src := numberedSessions("", 2, reviewNow)
	src.segments["s-01"][0].Cwd = initTestGitRepo(t, "https://github.com/org-a/app.git")
	src.segments["s-02"][0].Cwd = initTestGitRepo(t, "https://github.com/org-b/secret.git")
	st := twoOrgState(reviewNow, false)
	st.Profile = "default"
	srv := httptest.NewServer(c)
	t.Cleanup(srv.Close)
	o := uploadOpts(t.TempDir(), st, srv, reviewNow, src)
	o.ReviewUploads = true
	o.UserIDFor = func(routing.Project, string) string { return "person" }
	o.ReviewRequest = uuid.NewString()
	o.Supervised = true
	return o, src
}

func TestReviewProjectLocalPasses(t *testing.T) {
	c := new(reviewCapture)
	o, src := twoReviewProjects(t, c)
	freezeThenCancel(t, o)
	src.files[0].CompanionReadError = "changed"
	o.Holdings = stubHoldings{errByProject: map[string]error{"project-b": errors.New("offline")}}
	for i := range 3 {
		sum, err := Upload(t.Context(), o)
		if err != nil || !sum.PendingReview || len(sum.ProjectIssues) != 1 || len(c.ends) != (i+1)/3 {
			t.Fatal(i, sum, err, c.ends)
		}
	}
	requireClose(t, o, c, 1, 0, 1)
	o.Holdings = stubHoldings{}
	if sum, err := Upload(t.Context(), o); err != nil || sum.PendingReview || len(c.ends) != 2 || sum.SentSessions != 1 {
		t.Fatal(sum, err, c.ends)
	}
	requireClose(t, o, c, 1, 1)
}

func TestReviewControlFairness(t *testing.T) {
	c := new(reviewCapture)
	o, _ := twoReviewProjects(t, c)
	var projects []string
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		project := r.Header.Get(sendas.ProjectHeader)
		projects = append(projects, project)
		if project == "project-b" || n <= 2 {
			w.Header().Set("Retry-After", "61")
			w.WriteHeader(429)
			return
		}
		w.WriteHeader(204)
	}
	if sum, err := Upload(t.Context(), o); err != nil || sum.SentSessions != 2 || len(c.ends) != 2 {
		t.Fatal(sum, err, c.ends)
	}
	o.Now = func() time.Time { return reviewNow.Add(2 * time.Minute) }
	o.ReviewAllowed = func() bool { return true }
	for range 3 {
		if err := RetryHistoryEnd(t.Context(), o); err != nil {
			t.Fatal(err)
		}
	}
	if len(projects) != 4 || projects[0] == projects[1] || projects[2] == projects[3] {
		t.Fatal(projects)
	}
	for i := range 2 {
		if !bytes.Equal(c.ends[i], c.ends[2]) && !bytes.Equal(c.ends[i], c.ends[3]) {
			t.Fatal("changed payload")
		}
	}
}

func TestReviewReplacementDoesNotSaveACK(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	var changed atomic.Bool
	o.ReviewAllowed = func() bool { return !changed.Load() }
	c.endResponse = func(w http.ResponseWriter, _ *http.Request, n int) {
		if n == 1 {
			changed.Store(true)
		}
		w.WriteHeader(204)
	}
	if _, err := Upload(t.Context(), o); err != nil {
		t.Fatal(err)
	}
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 1 {
		t.Fatal(err, c.ends)
	}
	changed.Store(false)
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1]) {
		t.Fatal(err, c.ends)
	}
}

func TestReviewDataGenerationFence(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 1, reviewNow))
	var changed atomic.Bool
	o.ReviewAllowed = func() bool { return !changed.Load() }
	o.Progress = func(ev ProgressEvent) {
		if ev.Kind == ProgressPlan {
			changed.Store(true)
		}
	}
	if _, err := Upload(t.Context(), o); err != nil || len(c.markers) != 0 || len(c.ends) != 0 {
		t.Fatal(err, c.markers, c.ends)
	}
	changed.Store(false)
	o.Progress = nil
	if _, err := Upload(t.Context(), o); err != nil || len(c.markers) != 1 || c.markers[0] == "" {
		t.Fatal(err, c.markers)
	}
}

func TestReviewCancelledEndReplay(t *testing.T) {
	c := new(reviewCapture)
	o := reviewOptions(t, c, numberedSessions("", 0, reviewNow))
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	c.endResponse = func(w http.ResponseWriter, r *http.Request, n int) {
		if n == 1 {
			cancel()
			<-r.Context().Done()
			return
		}
		w.WriteHeader(204)
	}
	_, _ = Upload(ctx, o)
	o.ReviewAllowed = func() bool { return true }
	if err := RetryHistoryEnd(t.Context(), o); err != nil || len(c.ends) != 2 || !bytes.Equal(c.ends[0], c.ends[1]) {
		t.Fatal(err, c.ends)
	}
}
