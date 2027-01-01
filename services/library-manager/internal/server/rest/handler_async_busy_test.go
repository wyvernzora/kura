package rest

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/series"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

const (
	busySeriesPath = "/api/library/v1/series/tvdb:1"
	stageEp1       = `{"episodes":[{"episode":"S01E01","media":"inbox:ep1.mkv"}]}`
	stageEp2       = `{"episodes":[{"episode":"S01E02","media":"inbox:ep2.mkv"}]}`
	stageEp1Other  = `{"episodes":[{"episode":"S01E01","media":"inbox:ep2.mkv"}]}`
	stageTrash1    = `{"trash":[{"path":"series:old1.mkv"}]}`
	stageTrash2    = `{"trash":[{"path":"series:old2.mkv"}]}`
	stageExtra1    = `{"extras":[{"season":1,"source":"inbox:ep1.mkv"}]}`
	stageExtra2    = `{"extras":[{"season":1,"source":"inbox:ep2.mkv"}]}`
)

type busyFixture struct {
	srv *Server
	ref refs.Series
	// hold keeps every submitted job running for as long as the test has
	// it locked: each job kind passes through it before doing any work.
	hold     sync.Mutex
	started  chan string
	terminal chan string
}

func (f *busyFixture) pass() {
	f.hold.Lock()
	f.hold.Unlock() //nolint:gocritic,staticcheck // waiting for the lock is the point
}

type heldCoordinator struct {
	coord.Coordinator
	pass func()
}

func (c heldCoordinator) WithSeries(ctx context.Context, ref refs.Series, fn func() error) error {
	c.pass()
	return c.Coordinator.WithSeries(ctx, ref, fn)
}

type stubInspector struct{}

func (stubInspector) Inspect(context.Context, string) (media.Info, error) {
	return media.Info{Resolution: "1920x1080"}, nil
}

func newBusyFixture(t *testing.T) *busyFixture {
	t.Helper()
	f := &busyFixture{started: make(chan string, 16), terminal: make(chan string, 16)}
	libRoot, inboxRoot := t.TempDir(), t.TempDir()
	coordinator := heldCoordinator{Coordinator: coord.NewMCPCoordinator(), pass: f.pass}
	registry := jobs.NewRegistry(context.Background(), jobs.Config{
		OnJobStarted:  func(kind string) { f.started <- kind },
		OnJobTerminal: func(_, state string, _ time.Duration) { f.terminal <- state },
	}, nil)
	t.Cleanup(func() { registry.Shutdown(time.Second) })
	index := indexfile.New(libRoot, indexfile.Config{
		BuildOptions: indexfile.DefaultBuildOptions(),
		Guard: func(ctx context.Context, fn func() error) error {
			f.pass()
			return coordinator.WithIndex(ctx, fn)
		},
	})
	f.srv = NewServer(Deps{Workflow: workflow.Deps{
		LibRoot:     libRoot,
		InboxRoot:   inboxRoot,
		Index:       index,
		Coordinator: coordinator,
		Provider: func() (provider.Source, error) {
			f.pass()
			return nil, errors.New("no provider in this test")
		},
		Inspector: stubInspector{},
		Now:       time.Now,
		Jobs:      registry,
	}})

	ref, err := refs.ParseSeries("Show")
	if err != nil {
		t.Fatal(err)
	}
	f.ref = ref
	model := &series.Series{Ref: ref, Metadata: "tvdb:1", Episodes: map[refs.Episode]series.Episode{}}
	for n, name := range map[int]string{1: "ep1.mkv", 2: "ep2.mkv"} {
		ep, err := refs.NewEpisode(1, n)
		if err != nil {
			t.Fatal(err)
		}
		model.Episodes[ep] = series.Episode{}
		if err := os.WriteFile(filepath.Join(inboxRoot, name), []byte(name), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := seriesfile.SaveCAS(libRoot, model, coord.NewMutator("test")); err != nil {
		t.Fatal(err)
	}
	if err := index.SaveModel(context.Background(), model, coord.NewMutator("test")); err != nil {
		t.Fatal(err)
	}
	return f
}

func (f *busyFixture) post(path, body string) *httptest.ResponseRecorder {
	return f.postContext(context.Background(), path, body)
}

func (f *busyFixture) postContext(ctx context.Context, path, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, path, strings.NewReader(body))
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

func (f *busyFixture) stagedEpisodes(t *testing.T) int {
	t.Helper()
	model, err := seriesfile.Load(f.srv.deps.Workflow.LibRoot, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	staged := 0
	for _, ep := range model.Episodes {
		if ep.Staged != nil {
			staged++
		}
	}
	return staged
}

func wantAccepted(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var ack api.JobAccepted
	if err := json.Unmarshal(rec.Body.Bytes(), &ack); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	if rec.Code != http.StatusAccepted || ack.JobID == "" {
		t.Fatalf("status = %d, want 202 with a job id, body=%s", rec.Code, rec.Body)
	}
	if got := rec.Header().Get(headerJobID); got != ack.JobID {
		t.Fatalf("%s = %q, want %q", headerJobID, got, ack.JobID)
	}
	return ack.JobID
}

func wantBusy(t *testing.T, rec *httptest.ResponseRecorder, scope, runningID string) {
	t.Helper()
	if rec.Code != http.StatusConflict {
		t.Fatalf("status = %d, want 409, body=%s", rec.Code, rec.Body)
	}
	var env struct {
		Kind    string `json:"kind"`
		Message string `json:"message"`
		Data    struct {
			Existing struct {
				JobID string `json:"jobId"`
			} `json:"existing"`
		} `json:"data"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil {
		t.Fatalf("decode %s: %v", rec.Body, err)
	}
	if env.Kind != "busy" || env.Data.Existing.JobID != runningID || !strings.HasPrefix(env.Message, scope+" busy: ") || !strings.Contains(env.Message, runningID) {
		t.Fatalf("envelope = %s, want %s busy naming job %s", rec.Body, scope, runningID)
	}
	for _, name := range []string{headerJobID, "Retry-After"} {
		if got, present := rec.Header()[http.CanonicalHeaderKey(name)]; present {
			t.Fatalf("%s = %q on a rejected submission", name, got)
		}
	}
}

func TestOverlappingStageRequestsNeverLoseAnEpisode(t *testing.T) {
	f := newBusyFixture(t)
	bodies := []string{stageEp1, stageEp2}
	recs := make([]*httptest.ResponseRecorder, len(bodies))

	f.hold.Lock()
	var wg sync.WaitGroup
	for i, body := range bodies {
		wg.Go(func() { recs[i] = f.post(busySeriesPath+"/stage", body) })
	}
	wg.Wait()

	won, lost := 0, 1
	if recs[won].Code == http.StatusConflict {
		won, lost = lost, won
	}
	wantBusy(t, recs[lost], "series Show", wantAccepted(t, recs[won]))

	f.hold.Unlock()
	if state := <-f.terminal; state != "succeeded" {
		t.Fatalf("accepted stage = %s, want succeeded", state)
	}
	if got := f.stagedEpisodes(t); got != 1 {
		t.Fatalf("staged episodes = %d, want only the accepted one", got)
	}

	wantAccepted(t, f.post(busySeriesPath+"/stage", bodies[lost]))
	if state := <-f.terminal; state != "succeeded" {
		t.Fatalf("retried stage = %s, want succeeded", state)
	}
	if got := f.stagedEpisodes(t); got != 2 {
		t.Fatalf("staged episodes = %d, want both", got)
	}
}

func TestSubmissionAgainstRunningJob(t *testing.T) {
	const (
		scan    = busySeriesPath + "/scan"
		stage   = busySeriesPath + "/stage"
		scanAll = "/api/library/v1/scan"
		reindex = "/api/library/v1/reindex"
	)
	tests := []struct {
		name                     string
		runningPath, running     string
		submittedPath, submitted string
		join                     bool
	}{
		{"identical scan joins", scan, `{"refresh":true}`, scan, `{"refresh":true}`, true},
		{"scan with other options", scan, `{}`, scan, `{"refresh":true}`, false},
		{"scan with other metadataOnly", scan, `{}`, scan, `{"metadataOnly":true}`, false},
		{"scan with other ordering", scan, `{}`, scan, `{"ordering":"dvd"}`, false},
		{"scan against stage", stage, stageEp1, scan, `{}`, false},
		{"stage against scan", scan, `{}`, stage, stageEp1, false},
		{"identical stage joins", stage, stageEp1, stage, stageEp1, true},
		{"stage with other media for the same episode", stage, stageEp1, stage, stageEp1Other, false},
		{"stage with other trash", stage, stageTrash1, stage, stageTrash2, false},
		{"stage with other extras", stage, stageExtra1, stage, stageExtra2, false},
		{"identical reindex joins", reindex, ``, reindex, ``, true},
		{"reindex against scan_all", scanAll, `{}`, reindex, ``, false},
		{"scan_all against reindex", reindex, ``, scanAll, `{}`, false},
		{"scan_all with other concurrency joins", scanAll, `{"concurrency":1}`, scanAll, `{"concurrency":2}`, true},
		{"scan_all with other metadataOnly", scanAll, `{}`, scanAll, `{"metadataOnly":true}`, false},
		{"scan_all with other refresh", scanAll, `{}`, scanAll, `{"refresh":true}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newBusyFixture(t)
			f.hold.Lock()
			defer f.hold.Unlock()
			running := wantAccepted(t, f.post(tt.runningPath, tt.running))
			rec := f.post(tt.submittedPath, tt.submitted)
			if tt.join {
				if got := wantAccepted(t, rec); got != running {
					t.Fatalf("joined job = %s, want the running %s", got, running)
				}
			} else {
				scope := "series Show"
				if tt.submittedPath == scanAll || tt.submittedPath == reindex {
					scope = "library"
				}
				wantBusy(t, rec, scope, running)
			}
			if n := len(f.started); n != 1 {
				t.Fatalf("started jobs = %d, want 1", n)
			}
		})
	}
}

func TestBusyAnswerWhenClientHasGone(t *testing.T) {
	f := newBusyFixture(t)
	f.hold.Lock()
	defer f.hold.Unlock()
	running := wantAccepted(t, f.post(busySeriesPath+"/stage", stageEp1))

	gone, cancel := context.WithCancel(context.Background())
	cancel()
	// A select over two ready channels picks at random, so one request could
	// pass by luck; a hundred cannot.
	for range 100 {
		wantBusy(t, f.postContext(gone, busySeriesPath+"/stage", stageEp2), "series Show", running)
	}
}

func TestReconcileApplyAgainstRunningApply(t *testing.T) {
	f := newBusyFixture(t)
	wantAccepted(t, f.post(busySeriesPath+"/stage", stageEp1))
	if state := <-f.terminal; state != "succeeded" {
		t.Fatalf("stage = %s, want succeeded", state)
	}
	rec := f.post(busySeriesPath+"/reconcile/plan", "")
	var plan struct {
		Token string `json:"token"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &plan); err != nil || plan.Token == "" {
		t.Fatalf("plan: status=%d err=%v body=%s", rec.Code, err, rec.Body)
	}

	f.hold.Lock()
	apply := busySeriesPath + "/reconcile/apply"
	running := wantAccepted(t, f.post(apply, `{"token":"`+plan.Token+`"}`))
	if got := wantAccepted(t, f.post(apply, `{"token":"`+plan.Token+`"}`)); got != running {
		t.Fatalf("same token = job %s, want the running %s", got, running)
	}
	wantBusy(t, f.post(apply, `{"token":"another-token"}`), "series Show", running)
	wantBusy(t, f.post(busySeriesPath+"/stage", stageEp2), "series Show", running)

	f.hold.Unlock()
	if state := <-f.terminal; state != "succeeded" {
		t.Fatalf("apply = %s, want succeeded", state)
	}
}
