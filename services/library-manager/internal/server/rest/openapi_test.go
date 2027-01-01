package rest

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"cloud.google.com/go/civil"
	"github.com/getkin/kin-openapi/openapi3"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/series"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/server/rest/openapi"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/textnorm"
)

// contract checks live exchanges against the OpenAPI document, with every
// object schema closed so that an undocumented response field fails.
type contract struct {
	doc  *openapi3.T
	seen map[string]bool
}

func serve(srv *Server, method, target, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, httptest.NewRequest(method, target, strings.NewReader(body)))
	return rec
}

// closeObjects forbids undocumented properties in every object schema that
// does not declare itself a free-form map.
func closeObjects(node any) {
	switch node := node.(type) {
	case map[string]any:
		if node["type"] == "object" && node["additionalProperties"] == nil {
			node["additionalProperties"] = false
		}
		for _, child := range node {
			closeObjects(child)
		}
	case []any:
		for _, child := range node {
			closeObjects(child)
		}
	}
}

// loadContract bundles the contract from its sources, so that it does not
// depend on generated files.
func loadContract(t *testing.T) *contract {
	t.Helper()
	raw, err := openapi.Bundle("openapi/openapi.yaml", false)
	if err != nil {
		t.Fatal(err)
	}
	var generic map[string]any
	if err := json.Unmarshal(raw, &generic); err != nil {
		t.Fatal(err)
	}
	closeObjects(generic)
	if raw, err = json.Marshal(generic); err != nil {
		t.Fatal(err)
	}
	doc, err := openapi3.NewLoader().LoadFromData(raw)
	if err != nil {
		t.Fatal(err)
	}
	return &contract{doc: doc, seen: map[string]bool{}}
}

// operations indexes the documented operations by operationId.
func operations(doc *openapi3.T) map[string]documentedOperation {
	out := map[string]documentedOperation{}
	for path, item := range doc.Paths.Map() {
		for method, op := range item.Operations() {
			out[op.OperationID] = documentedOperation{method: method, path: path, Operation: op}
		}
	}
	return out
}

type documentedOperation struct {
	*openapi3.Operation
	method, path string
}

var pathParameter = regexp.MustCompile(`\\\{[^/]+\\\}`)

// call sends one request for the named operation and checks it and its
// response against the contract. It returns the decoded response body.
func (c *contract) call(t *testing.T, srv *Server, id string, want int, target, body string) map[string]any {
	t.Helper()
	op, ok := operations(c.doc)[id]
	if !ok {
		t.Fatalf("operation %s is not documented", id)
	}
	parsed, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	route := pathParameter.ReplaceAllString(regexp.QuoteMeta(op.path), `[^/]+`)
	if !regexp.MustCompile("^" + route + "$").MatchString(parsed.Path) {
		t.Fatalf("%s is not at %s", id, parsed.Path)
	}
	for name := range parsed.Query() {
		if op.Parameters.GetByInAndName(openapi3.ParameterInQuery, name) == nil {
			t.Fatalf("%s does not document query parameter %q", id, name)
		}
	}
	if body != "" && want < http.StatusBadRequest {
		var value any
		if err := json.Unmarshal([]byte(body), &value); err != nil {
			t.Fatal(err)
		}
		schema := op.RequestBody.Value.Content.Get("application/json").Schema.Value
		if err := schema.VisitJSON(value, openapi3.VisitAsRequest()); err != nil {
			t.Fatalf("%s accepted a request the contract rejects: %v", id, err)
		}
	}

	rec := serve(srv, op.method, target, body)
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d, body=%s", op.method, target, rec.Code, want, rec.Body.String())
	}
	return c.checkResponse(t, op, rec)
}

func (c *contract) checkResponse(t *testing.T, op documentedOperation, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	documented := op.Responses.Status(rec.Code)
	if documented == nil {
		t.Fatalf("%s does not document status %d", op.OperationID, rec.Code)
	}
	for name := range documented.Value.Headers {
		if _, ok := rec.Header()[http.CanonicalHeaderKey(name)]; !ok {
			t.Errorf("%s %d: documented header %s is missing", op.OperationID, rec.Code, name)
		}
	}
	c.seen[fmt.Sprintf("%s %d", op.OperationID, rec.Code)] = true
	if len(documented.Value.Content) == 0 {
		if rec.Body.Len() != 0 {
			t.Fatalf("%s %d: undocumented body %s", op.OperationID, rec.Code, rec.Body.String())
		}
		return nil
	}
	contentType := rec.Header().Get("Content-Type")
	content := documented.Value.Content.Get(contentType)
	if content == nil {
		t.Fatalf("%s %d: undocumented Content-Type %q", op.OperationID, rec.Code, contentType)
	}
	if !strings.HasPrefix(contentType, "application/json") {
		return nil
	}
	var value map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &value); err != nil {
		t.Fatalf("%s %d: %v", op.OperationID, rec.Code, err)
	}
	err := content.Schema.Value.VisitJSON(value, openapi3.VisitAsResponse(), openapi3.EnableFormatValidation(), openapi3.MultiErrors())
	if err != nil {
		t.Errorf("%s %d violates the contract: %v\nbody: %s", op.OperationID, rec.Code, err, rec.Body.String())
	}
	return value
}

// await polls a job through the contract until it is terminal. A succeeded job
// must carry its result.
func (c *contract) await(t *testing.T, srv *Server, ack map[string]any, wantState string) map[string]any {
	t.Helper()
	id, _ := ack["jobId"].(string)
	if id == "" {
		t.Fatalf("no jobId in %v", ack)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		job := c.call(t, srv, "get_job", http.StatusOK, "/api/library/v1/jobs/"+id, "")
		if job["state"] != "running" {
			if job["state"] != wantState {
				t.Fatalf("job = %v, want state %s", job, wantState)
			}
			if wantState == "succeeded" && job["result"] == nil {
				t.Fatalf("succeeded job = %v, want a result", job)
			}
			return job
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("job %s did not finish", id)
	return nil
}

// contractProvider knows every series but 404 and adds the ordering it is asked
// for to the title. A non-nil gate blocks GetSeries until it is closed.
type contractProvider struct {
	provider.Source
	gate chan struct{}
}

func (*contractProvider) Key() string { return "tvdb" }

func (p *contractProvider) GetSeries(ctx context.Context, id, ordering string) (provider.Series, error) {
	if p.gate != nil {
		select {
		case <-p.gate:
		case <-ctx.Done():
			return provider.Series{}, ctx.Err()
		}
	}
	summary, err := p.GetSeriesSummary(ctx, id)
	if err != nil {
		return provider.Series{}, err
	}
	summary.PreferredTitle = textnorm.NFC("Show" + ordering)
	episode := func(number int, aired string) provider.Episode {
		ref, err := refs.NewEpisode(1, number)
		if err != nil {
			panic(err)
		}
		return provider.Episode{Ref: ref, Aired: aired, PreferredTitle: textnorm.NFC("Preferred"), CanonicalTitle: textnorm.NFC("Canonical")}
	}
	return provider.Series{
		SeriesSummary: summary,
		Seasons: []provider.Season{{Number: 1, Episodes: []provider.Episode{
			episode(1, "2020-01-01"), episode(2, "2020-01-08"), episode(3, "2099-01-01"),
		}}},
		Poster: summary.Poster,
	}, nil
}

func (*contractProvider) GetSeriesSummary(_ context.Context, id string) (provider.SeriesSummary, error) {
	if id == "404" {
		return provider.SeriesSummary{}, provider.ErrNotFound
	}
	return provider.SeriesSummary{
		MetadataRef:    refs.Metadata("tvdb:" + id),
		PreferredTitle: textnorm.NFC("Show"),
		CanonicalTitle: textnorm.NFC("Canonical Show"),
		Year:           2020,
		FirstAired:     "2020-01-01",
		Genres:         []string{"Animation"},
		Poster:         provider.Artwork{URL: "https://example.com/p.jpg", ThumbnailURL: "https://example.com/t.jpg", Language: "en"},
	}, nil
}

func (p *contractProvider) Search(ctx context.Context, _ textnorm.NFCString, _ provider.SearchOptions) ([]provider.SearchResult, error) {
	first, _ := p.GetSeriesSummary(ctx, "1")
	second, _ := p.GetSeriesSummary(ctx, "5")
	first.Genres, second.Genres = nil, nil
	return []provider.SearchResult{{SeriesSummary: first, MatchSource: "title"}, {SeriesSummary: second}}, nil
}

type contractInspector struct{}

func (contractInspector) Inspect(context.Context, string) (media.Info, error) {
	return media.Info{VideoCodec: "AVC", Resolution: "1920x1080"}, nil
}

// newContractServer returns a server whose library tracks tvdb:1, a series
// with one file on disk, and holds one untracked directory.
func newContractServer(t *testing.T) (srv *Server, source *contractProvider) {
	t.Helper()
	srv, inbox := newInboxTestServer(t)
	source = &contractProvider{}
	srv.deps.Workflow.Provider = func() (provider.Source, error) { return source, nil }
	srv.deps.Workflow.Inspector = contractInspector{}

	for _, rel := range []string{"e1.mkv", "e2.mkv", "e2.ass", "extras/a.mkv", "extras/b.mkv", "menu.mkv"} {
		writeInboxFile(t, inbox, rel)
	}
	library := srv.deps.Workflow.LibRoot
	for _, rel := range []string{
		"Show/Season 1/Show - S01E01 (WebRip 1080p).mkv",
		"Show/Season 1/Show - S01E01 (WebRip 1080p).en.ass",
		"Show/Season 1/Extra/clip.mkv",
		"Show/Season 1/loser.mkv",
		"Untracked/file.mkv",
	} {
		writeInboxFile(t, library, rel)
	}
	seedSeries(t, srv, &series.Series{
		Ref:            mustSeriesRef(t, "Show"),
		Metadata:       "tvdb:1",
		PreferredTitle: textnorm.NFC("Show"),
		Tags:           []string{"priority:high"},
		Episodes: map[refs.Episode]series.Episode{
			mustEpisodeRef(t, "S01E01"): {AirDate: civil.Date{Year: 2020, Month: time.January, Day: 1}},
			// The provider does not know this episode, and it holds media.
			mustEpisodeRef(t, "S01E09"): {Active: &media.Record{
				Path:       filepath.Join(library, "Show", "Season 1", "gone.mkv"),
				Source:     media.SourceWebRip,
				Resolution: mustResolution(t, "1920x1080"),
				Size:       1,
				MTime:      time.Unix(1, 0).UTC(),
			}},
		},
	})
	return srv, source
}

const showPath = "/api/library/v1/series/tvdb:1"

func TestOpenAPI_HandlersMatchContract(t *testing.T) {
	srv, source := newContractServer(t)
	c := loadContract(t)

	// A running job, and the answers other submissions get meanwhile.
	source.gate = make(chan struct{})
	scan := c.call(t, srv, "scan_series", http.StatusAccepted, showPath+"/scan", "")
	if job := c.call(t, srv, "get_job", http.StatusOK, fmt.Sprint(scan["statusUrl"]), ""); job["state"] != "running" {
		t.Fatalf("job = %v, want running", job)
	}
	c.call(t, srv, "scan_series", http.StatusConflict, showPath+"/scan", `{"refresh":true}`)
	c.call(t, srv, "apply_series_reconcile", http.StatusConflict, showPath+"/reconcile/apply", `{"token":"abc"}`)
	c.call(t, srv, "stage_series_media", http.StatusConflict, showPath+"/stage", `{"trash":[{"path":"series:a"}]}`)
	close(source.gate)
	scanned := c.await(t, srv, scan, "succeeded")
	result := scanned["result"].(map[string]any)
	if len(result["synced"].([]any)) == 0 || len(result["skipped"].([]any)) == 0 {
		t.Errorf("scan result = %v, want synced and skipped entries", result)
	}
	if orphans, _ := result["orphanSlots"].([]any); !slices.Equal(orphans, []any{"S01E0009"}) {
		t.Errorf("orphanSlots = %v, want S01E0009", result["orphanSlots"])
	}
	again := c.await(t, srv, c.call(t, srv, "scan_series", http.StatusAccepted, showPath+"/scan", ""), "succeeded")
	if orphans, ok := again["result"].(map[string]any)["orphanSlots"]; !ok || orphans != nil {
		t.Errorf("orphanSlots without orphans = %v, want null", orphans)
	}
	// TestSubmissionAgainstRunningJob notices a scan option that the handler
	// ignores, but not two that it swaps.
	quick := c.await(t, srv, c.call(t, srv, "scan_series", http.StatusAccepted, showPath+"/scan", `{"metadataOnly":true,"ordering":"dvd"}`), "succeeded")
	if synced := quick["result"].(map[string]any)["synced"].([]any); len(synced) != 0 {
		t.Errorf("metadataOnly scan = %v, want no files", synced)
	}
	if title := c.call(t, srv, "get_series", http.StatusOK, showPath, "")["preferredTitle"]; title != "Showdvd" {
		t.Errorf("title after a scan with ordering dvd = %v, want Showdvd", title)
	}

	// Without staged intent or misplaced files there is nothing to plan.
	empty := c.call(t, srv, "plan_series_reconcile", http.StatusOK, showPath+"/reconcile/plan", "")
	if changes, ok := empty["plan"].(map[string]any)["changes"]; !ok || changes != nil || empty["token"] != nil {
		t.Errorf("empty plan = %v, want null changes and no token", empty)
	}

	// Staged intent on every axis, then a plan with real changes.
	const batch = `{
		"episodes": [
			{"episode": "S01E01", "media": "inbox:e1.mkv", "source": "BluRay", "replace": true},
			{"episode": "S01E0002", "media": "inbox:e2.mkv", "source": "WebRip", "companions": ["inbox:e2.ass"], "attrs": {"origin": "indexer"}}
		],
		"trash": [{"path": "series:Season 1/loser.mkv"}],
		"extras": [{"season": 1, "source": "inbox:extras", "prefix": "bonus"}, {"season": 1, "source": "inbox:menu.mkv"}]
	}`
	stage := func() map[string]any {
		t.Helper()
		staged := c.await(t, srv, c.call(t, srv, "stage_series_media", http.StatusAccepted, showPath+"/stage", batch), "succeeded")["result"].(map[string]any)
		if len(staged["episodes"].([]any)) != 2 || len(staged["trash"].([]any)) != 1 || len(staged["extras"].([]any)) != 2 {
			t.Fatalf("stage result = %v", staged)
		}
		return staged
	}
	staged := stage()
	trashID, extraID := staged["trash"].([]any)[0].(map[string]any)["id"], staged["extras"].([]any)[0].(map[string]any)["id"]
	const reset = showPath + "/reset"
	c.checkExchanges(t, srv, []exchange{
		{"reset_series_staging", 400, reset, `{"episode":"S01E02"}`, "S01E02"},
		{"reset_series_staging", 400, reset, `{"trashIds":["x"]}`, "trashIds"},
		{"reset_series_staging", 400, reset, `{"extraIds":["x"]}`, "extraIds"},
		{"reset_series_staging", 200, reset, `{"episode":"S01E0002"}`, `{"record":{"attrs":{"origin":"indexer"},"codec":"AVC","companions":[{`},
		{"reset_series_staging", 422, reset, `{"episode":"S01E0002"}`, "no_staged"},
		{"reset_series_staging", 200, reset, fmt.Sprintf(`{"trashIds":[%q]}`, trashID), fmt.Sprintf(`{"trashRemoved":[%q]}`, trashID)},
		{"reset_series_staging", 200, reset, fmt.Sprintf(`{"extraIds":[%q]}`, extraID), fmt.Sprintf(`{"extraRemoved":[%q]}`, extraID)},
		{"reset_series_staging", 200, reset, `{"all":true}`, `"records":[{"episode":"S01E0001"`},
	})
	stage()
	show := c.call(t, srv, "get_series", http.StatusOK, showPath, "")
	for _, field := range []string{"stagedTrash", "stagedExtras", "artwork", "tags", "seasons"} {
		if show[field] == nil {
			t.Errorf("series has no %s: %v", field, show)
		}
	}
	plan := c.call(t, srv, "plan_series_reconcile", http.StatusOK, showPath+"/reconcile/plan", "")
	detail := plan["plan"].(map[string]any)
	if len(detail["changes"].([]any)) != 2 || len(detail["trashItems"].([]any)) != 1 || len(detail["extras"].([]any)) != 2 {
		t.Fatalf("plan = %v", plan)
	}
	if detail["changes"].([]any)[0].(map[string]any)["replaced"] == nil {
		t.Errorf("first change replaces nothing: %v", detail["changes"])
	}

	// A missing file refuses the apply and keeps the token.
	apply := fmt.Sprintf(`{"token":%q}`, plan["token"])
	stagedFile := filepath.Join(srv.deps.Workflow.InboxRoot, "e2.mkv")
	if err := os.Remove(stagedFile); err != nil {
		t.Fatal(err)
	}
	refused := c.await(t, srv, c.call(t, srv, "apply_series_reconcile", http.StatusAccepted, showPath+"/reconcile/apply", apply), "failed")
	failure := refused["error"].(map[string]any)
	missing, _ := failure["data"].(map[string]any)
	if paths, _ := missing["paths"].([]any); failure["kind"] != "not_found" || !slices.Equal(paths, []any{"inbox:e2.mkv"}) || missing["total"] != 1.0 {
		t.Errorf("apply without e2.mkv = %v, want not_found naming it", failure)
	}
	writeInboxFile(t, srv.deps.Workflow.InboxRoot, "e2.mkv")

	// The token applies once. Spending it again fails the job, not the call.
	applied := c.await(t, srv, c.call(t, srv, "apply_series_reconcile", http.StatusAccepted, showPath+"/reconcile/apply", apply), "succeeded")
	if applied["result"].(map[string]any)["AppliedSteps"] == 0.0 {
		t.Errorf("apply result = %v, want applied steps", applied["result"])
	}
	spent := c.await(t, srv, c.call(t, srv, "apply_series_reconcile", http.StatusAccepted, showPath+"/reconcile/apply", apply), "failed")
	if kind := spent["error"].(map[string]any)["kind"]; kind != "plan_applied" || spent["result"] != nil {
		t.Errorf("spent token job = %v, want plan_applied and no result", spent)
	}

	// Library-wide jobs, with a directory that cannot be read as a series.
	library := srv.deps.Workflow.LibRoot
	writeInboxFile(t, library, "Broken/.kura/series.json")
	source.gate = make(chan struct{})
	scanAll := c.call(t, srv, "scan_library", http.StatusAccepted, "/api/library/v1/scan", `{"concurrency":1}`)
	c.call(t, srv, "scan_library", http.StatusConflict, "/api/library/v1/scan", `{"refresh":true}`)
	c.call(t, srv, "reindex_library", http.StatusConflict, "/api/library/v1/reindex", "")
	close(source.gate)
	if job := c.await(t, srv, scanAll, "succeeded"); job["kind"] != "scan_all" {
		t.Errorf("job kind = %v, want scan_all", job["kind"])
	}
	reindex := c.call(t, srv, "reindex_library", http.StatusAccepted, "/api/library/v1/reindex", "")
	if job := c.await(t, srv, reindex, "succeeded"); job["kind"] != "reindex" {
		t.Errorf("job kind = %v, want reindex", job["kind"])
	}

	// The stream replays how a job ended, after its last progress.
	for id, want := range map[any]string{
		applied["jobId"]: "\n\nevent: result\ndata: {",
		spent["jobId"]:   "event: error\ndata: {",
	} {
		stream := serve(srv, http.MethodGet, fmt.Sprintf("/api/library/v1/jobs/%s/stream", id), "")
		c.checkResponse(t, operations(c.doc)["stream_job"], stream)
		if !strings.Contains(stream.Body.String(), want) {
			t.Errorf("stream = %s, want %s", stream.Body, want)
		}
	}

	checkListContract(t, c, srv)
	checkShowContract(t, c, srv)
	checkInboxContract(t, c, srv)
	checkSeriesExchanges(t, c, srv)
	checkTrashContract(t, c, srv)
	checkErrorContract(t, c, srv)
	checkServerFailures(t, c, srv)
	checkNotReady(t, c)

	// No route can be made to return these through its public inputs.
	c.checkCoverage(t, "apply_series_reconcile 500", "list_series 500",
		"reindex_library 500", "scan_library 500", "scan_series 500", "stage_series_media 500")
}

func checkListContract(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	const list = "/api/library/v1/series"
	statuses := map[string]bool{}
	cursor, pages := "", 0
	for {
		page := c.call(t, srv, "list_series", http.StatusOK, list+"?limit=1&cursor="+cursor, "")
		for _, row := range page["items"].([]any) {
			statuses[row.(map[string]any)["status"].(string)] = true
		}
		pages++
		next, ok := page["nextCursor"].(string)
		if !ok {
			break
		}
		cursor = next
	}
	if pages != 3 || !statuses["error"] || !statuses["untracked"] || !statuses["complete"] {
		t.Errorf("read %d pages with statuses %v, want the error, untracked and complete rows", pages, statuses)
	}
	if page := c.call(t, srv, "list_series", http.StatusOK, list+"?limit=1&status=complete,error&cursor="+cursor, ""); page["dataChanged"] != true {
		t.Errorf("cursor of another query = %v, want dataChanged", page)
	}
	page := c.call(t, srv, "list_series", http.StatusOK, list+"?status=complete&airing=false&tags=Priority:HIGH+!other", "")
	if len(page["items"].([]any)) != 1 {
		t.Errorf("filtered list = %v, want one row", page)
	}
	if page := c.call(t, srv, "list_series", http.StatusOK, list+"?airing=true", ""); len(page["items"].([]any)) != 0 {
		t.Errorf("airing list = %v, want no rows", page)
	}
	c.checkNotModified(t, srv, "list_series", list)
	c.call(t, srv, "list_series", http.StatusBadRequest, list+"?status=bogus", "")
	c.call(t, srv, "list_series", http.StatusUnprocessableEntity, list+"?cursor=bogus", "")
	c.call(t, srv, "list_series", http.StatusUnprocessableEntity, list+"?tags=b@d", "")
}

func checkShowContract(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	show := c.call(t, srv, "get_series", http.StatusOK, showPath+"?episodes=S1E1-2&status=present,missing&source=BluRay,WebRip&resolution=1080p", "")
	if season := show["seasons"].([]any)[0].(map[string]any); len(season["episodes"].([]any)) != 2 {
		t.Errorf("filtered season = %v, want both applied episodes", season)
	}
	c.call(t, srv, "get_series", http.StatusOK, showPath+"?preview=true", "")
	c.call(t, srv, "get_series", http.StatusOK, showPath+"?preview=true&episodes=S7", "")
	c.checkNotModified(t, srv, "get_series", showPath)
	c.call(t, srv, "get_series", http.StatusBadRequest, showPath+"?episodes=bogus", "")
	c.call(t, srv, "get_series", http.StatusNotFound, showPath+"?episodes=S7", "")
	c.call(t, srv, "get_series", http.StatusUnprocessableEntity, "/api/library/v1/series/other:1?preview=true", "")
	c.call(t, srv, "get_series", http.StatusInternalServerError, "/api/library/v1/series/tvdb:404?preview=true", "")
}

func checkInboxContract(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	const pack = "/api/library/v1/inbox?path=pack"
	for _, rel := range []string{"pack/a.mkv", "pack/b.txt", "pack/.c.mkv", "pack/sub/d.mkv", "pack/sub/deep/e.mkv"} {
		writeInboxFile(t, srv.deps.Workflow.InboxRoot, rel)
	}
	for query, want := range map[string]string{
		"":                               "inbox:pack/a.mkv inbox:pack/b.txt inbox:pack/sub",
		"&kind=dir":                      "inbox:pack/sub",
		"&kind=symlink":                  "",
		"&name_glob=*.txt":               "inbox:pack/b.txt",
		"&include_hidden=true":           "inbox:pack/.c.mkv inbox:pack/a.mkv inbox:pack/b.txt inbox:pack/sub",
		"&recursive=true&kind=file":      "inbox:pack/a.mkv inbox:pack/b.txt inbox:pack/sub/d.mkv inbox:pack/sub/deep/e.mkv",
		"&recursive=1&depth=2&kind=file": "inbox:pack/a.mkv inbox:pack/b.txt inbox:pack/sub/d.mkv",
	} {
		var got []string
		for _, entry := range c.call(t, srv, "list_inbox", http.StatusOK, pack+query, "")["entries"].([]any) {
			got = append(got, entry.(map[string]any)["path"].(string))
		}
		slices.Sort(got)
		if strings.Join(got, " ") != want {
			t.Errorf("inbox %q = %v, want %s", query, got, want)
		}
	}
	c.checkNotModified(t, srv, "list_inbox", pack)
	c.checkNotModified(t, srv, "list_inbox", "/api/library/v1/inbox")
}

// exchange is one request and a part of the answer it has to get.
type exchange struct {
	id           string
	status       int
	target, body string
	want         string
}

// checkExchanges sends one request after the other.
func (c *contract) checkExchanges(t *testing.T, srv *Server, exchanges []exchange) {
	t.Helper()
	for _, exchange := range exchanges {
		got, err := json.Marshal(c.call(t, srv, exchange.id, exchange.status, exchange.target, exchange.body))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), exchange.want) {
			t.Errorf("%s %s %s = %s, want %s", exchange.id, exchange.target, exchange.body, got, exchange.want)
		}
	}
}

func checkSeriesExchanges(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	const library, list, inbox = "/api/library/v1", "/api/library/v1/series", "/api/library/v1/inbox"
	c.checkExchanges(t, srv, []exchange{
		{"get_library", 200, library, "", fmt.Sprintf(`"libraryRoot":%q,"seriesCount":3`, srv.deps.Workflow.LibRoot)},

		{"list_inbox", 200, inbox, "", `"inbox:pack"`},
		{"list_inbox", 200, inbox + "?path=pack&limit=1", "", `"truncated":true`},
		{"list_inbox", 400, inbox + "?depth=-1", "", ""},
		{"list_inbox", 400, inbox + "?limit=abc", "", ""},
		{"list_inbox", 400, inbox + "?limit=99999", "", "5000"},
		{"list_inbox", 400, inbox + "?path=../etc", "", ""},
		{"list_inbox", 404, inbox + "?path=missing", "", ""},
		{"list_inbox", 500, inbox + "?kind=bogus", "", ""},

		{"resolve_series", 200, list + "/resolve", `{"terms":["Show"]}`, `"genres":["Animation"]`},
		{"resolve_series", 200, list + "/resolve", `{"terms":["tvdb:404"]}`, `{"candidates":[]}`},
		{"resolve_series", 400, list + "/resolve", `{"terms":[]}`, "terms"},
		{"resolve_series", 400, list + "/resolve", "", "invalid request body"},
		{"resolve_series", 400, list + "/resolve", `{"terms":"Show"}`, `"kind":"invalid_ref","message":"invalid request body`},
		{"resolve_series", 500, list + "/resolve", `{"terms":["tvdb:1","Show"]}`, "conflicting"},

		{"add_series", 201, list, `{"ref":"tvdb:5","directory":"New","ordering":"dvd"}`, `{"directory":"New","preferredTitle":"Showdvd","ref":"tvdb:5"}`},
		{"add_series", 400, list, `{"ref":"bogus"}`, "ref"},
		{"add_series", 400, list, `{"ref":"tvdb:6","directory":"a/b"}`, "directory"},
		{"add_series", 409, list, `{"ref":"tvdb:6"}`, "Show"},
		{"add_series", 409, list, `{"ref":"tvdb:1","directory":"Other"}`, "tvdb:1"},
		{"add_series", 422, list, `{"ref":"other:1"}`, "unsupported_provider"},
		{"add_series", 500, list, `{"ref":"tvdb:404"}`, ""},

		{"import_series", 400, list + "/import", `{"ref":"bogus","directory":"Untracked"}`, "ref"},
		{"import_series", 400, list + "/import", `{"ref":"tvdb:6"}`, "directory is required"},
		{"import_series", 404, list + "/import", `{"ref":"tvdb:6","directory":"Missing"}`, ""},
		{"import_series", 422, list + "/import", `{"ref":"other:1","directory":"Untracked"}`, "unsupported_provider"},
		{"import_series", 500, list + "/import", `{"ref":"tvdb:404","directory":"Untracked"}`, ""},
		{"import_series", 201, list + "/import", `{"ref":"tvdb:6","directory":"Untracked","ordering":"dvd"}`, `{"directory":"Untracked","preferredTitle":"Showdvd","ref":"tvdb:6"}`},
		{"import_series", 409, list + "/import", `{"ref":"tvdb:1","directory":"Show"}`, ""},
		{"import_series", 201, list + "/import", `{"ref":"tvdb:1","directory":"Show","force":true}`, `"Show"`},

		{"update_series_tags", 200, showPath + "/tags", `{"tags":["Priority:Low","!priority:HIGH"]}`, `{"ref":"tvdb:1","tags":["priority:low"]}`},
		{"update_series_tags", 400, showPath + "/tags", `{"add":["a"]}`, ""},
		{"update_series_tags", 422, showPath + "/tags", `{"tags":["not valid"]}`, "invalid_tag"},

		{"stage_series_media", 400, showPath + "/stage", `{}`, "at least one"},
		{"stage_series_media", 400, showPath + "/stage", `{"episodes":[{"episode":"oops","media":"inbox:a"}]}`, "episode"},
		{"recover_series_reconcile", 200, showPath + "/reconcile/recover", "", `{"cleared":false,"directory":"Show"}`},
		{"scan_library", 400, library + "/scan", `{"refresh":1}`, ""},
	})
}

// checkTrashContract starts with the two entries the apply made.
func checkTrashContract(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	const all, one = "/api/library/v1/trash", showPath + "/trash"
	c.checkNotModified(t, srv, "list_trash", all)
	c.checkNotModified(t, srv, "list_series_trash", one)
	var loser string
	for _, entry := range c.call(t, srv, "list_series_trash", http.StatusOK, one, "")["series"].([]any)[0].(map[string]any)["entries"].([]any) {
		if entry := entry.(map[string]any); entry["mediaPath"] == "series:Season 1/loser.mkv" {
			loser = entry["id"].(string)
		}
	}
	c.checkExchanges(t, srv, []exchange{
		{"list_trash", 200, all, "", `"totalEntries":2`},
		{"list_trash", 200, all + "?olderThan=1h", "", `"totalEntries":0`},
		{"list_trash", 400, all + "?olderThan=banana", "", "olderThan"},
		{"list_series_trash", 200, one + "?olderThan=1h", "", `"totalEntries":0`},
		{"list_series_trash", 400, one + "?olderThan=-1h", "", "olderThan"},
		{"empty_trash", 200, all + "?olderThan=1h", "", `"totalEntries":0`},
		{"empty_trash", 400, all + "?olderThan=banana", "", "olderThan"},
		{"empty_series_trash", 200, one + "?olderThan=1h", "", `"totalEntries":0`},
		{"empty_series_trash", 400, one + "?olderThan=banana", "", "olderThan"},
		{"restore_series_trash", 400, one + "/bogus/restore", "", "ulid"},
		{"restore_series_trash", 200, one + "/" + loser + "/restore", "", `{"episode":"S00E0000","restored":["series:Season 1/loser.mkv"]}`},
		{"restore_series_trash", 404, one + "/" + loser + "/restore", "", ""},
		{"empty_series_trash", 200, one, "", `"totalEntries":1`},
	})

	writeInboxFile(t, srv.deps.Workflow.LibRoot, "Show/.kura/trash/"+loser+"/meta.json")
	c.checkExchanges(t, srv, []exchange{
		{"list_trash", 500, all, "", ""},
		{"list_series_trash", 500, one, "", ""},
		{"empty_series_trash", 500, one, "", ""},
		{"empty_trash", 200, all, "", `"directory":"Show","error"`},
	})
}

func checkErrorContract(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	for id, route := range map[string]struct{ suffix, body string }{
		"get_series":               {"", ""},
		"scan_series":              {"/scan", ""},
		"plan_series_reconcile":    {"/reconcile/plan", ""},
		"apply_series_reconcile":   {"/reconcile/apply", `{"token":"abc"}`},
		"update_series_tags":       {"/tags", `{"tags":["a"]}`},
		"stage_series_media":       {"/stage", `{"trash":[{"path":"series:a"}]}`},
		"reset_series_staging":     {"/reset", `{"all":true}`},
		"recover_series_reconcile": {"/reconcile/recover", ""},
		"list_series_trash":        {"/trash", ""},
		"empty_series_trash":       {"/trash", ""},
		"restore_series_trash":     {"/trash/01ARZ3NDEKTSV4RRFFQ69G5FAV/restore", ""},
	} {
		c.call(t, srv, id, http.StatusBadRequest, "/api/library/v1/series/bogus"+route.suffix, route.body)
		c.call(t, srv, id, http.StatusNotFound, "/api/library/v1/series/tvdb:404"+route.suffix, route.body)
	}
	c.call(t, srv, "apply_series_reconcile", http.StatusBadRequest, showPath+"/reconcile/apply", `{"token":""}`)
	c.call(t, srv, "apply_series_reconcile", http.StatusBadRequest, showPath+"/reconcile/apply", `{"token":"abc","unknown":1}`)
	// A job history whose header was cut off.
	writeInboxFile(t, srv.deps.Workflow.LibRoot, ".kura/jobs/broken.jsonl")
	for id, suffix := range map[string]string{"get_job": "", "stream_job": "/stream"} {
		c.call(t, srv, id, http.StatusBadRequest, "/api/library/v1/jobs/b@d"+suffix, "")
		c.call(t, srv, id, http.StatusNotFound, "/api/library/v1/jobs/missing"+suffix, "")
		c.call(t, srv, id, http.StatusInternalServerError, "/api/library/v1/jobs/broken"+suffix, "")
	}
}

// checkServerFailures covers a series that another operation holds and one
// whose metadata cannot be read.
func checkServerFailures(t *testing.T, c *contract, srv *Server) {
	t.Helper()
	holder := coord.NewHolder("reconcile", "other")
	holder.PID = os.Getppid() // Alive, and not this process: recover clears its own claims.
	seedSeries(t, srv, &series.Series{
		Ref:        mustSeriesRef(t, "Held"),
		Metadata:   "tvdb:2",
		InProgress: &holder,
	})
	routes := map[string]struct{ suffix, body string }{
		"plan_series_reconcile":    {"/reconcile/plan", ""},
		"update_series_tags":       {"/tags", `{"tags":["a"]}`},
		"reset_series_staging":     {"/reset", `{"all":true}`},
		"recover_series_reconcile": {"/reconcile/recover", ""},
		"empty_series_trash":       {"/trash", ""},
		"restore_series_trash":     {"/trash/01ARZ3NDEKTSV4RRFFQ69G5FAV/restore", ""},
	}
	for id, route := range routes {
		c.call(t, srv, id, http.StatusConflict, "/api/library/v1/series/tvdb:2"+route.suffix, route.body)
	}
	recovered := c.call(t, srv, "recover_series_reconcile", http.StatusOK, "/api/library/v1/series/tvdb:2/reconcile/recover", `{"force":true}`)
	if recovered["cleared"] != true || recovered["priorHolder"] == nil {
		t.Errorf("recover = %v, want the cleared claim and its holder", recovered)
	}

	corrupt := filepath.Join(paths.SeriesDir(srv.deps.Workflow.LibRoot, mustSeriesRef(t, "Held")), ".kura", "series.json")
	if err := os.WriteFile(corrupt, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	for id, route := range routes {
		c.call(t, srv, id, http.StatusInternalServerError, "/api/library/v1/series/tvdb:2"+route.suffix, route.body)
	}
	c.call(t, srv, "get_series", http.StatusInternalServerError, "/api/library/v1/series/tvdb:2", "")
}

// checkNotReady lists while the first index rebuild is still running.
func checkNotReady(t *testing.T, c *contract) {
	t.Helper()
	srv := newTestServer(t)
	gate := make(chan struct{})
	index := indexfile.New(srv.deps.Workflow.LibRoot, indexfile.Config{
		BuildOptions: indexfile.DefaultBuildOptions(),
		Guard: func(_ context.Context, fn func() error) error {
			<-gate
			return fn()
		},
	})
	srv.deps.Workflow.Index = index
	index.TriggerRebuild(context.Background(), "test")
	c.call(t, srv, "list_series", http.StatusServiceUnavailable, "/api/library/v1/series", "")
	c.call(t, srv, "empty_trash", http.StatusInternalServerError, "/api/library/v1/trash", "")
	close(gate)
	if err := index.WaitReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	// The library is empty.
	c.checkNotModified(t, srv, "list_series", "/api/library/v1/series")
}

// checkNotModified repeats a read with the ETag it returned.
func (c *contract) checkNotModified(t *testing.T, srv *Server, id, target string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, target, http.NoBody)
	req.Header.Set(headerIfNoneMatch, serve(srv, http.MethodGet, target, "").Header().Get(headerETag))
	rec := httptest.NewRecorder()
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusNotModified {
		t.Fatalf("GET %s with its ETag = %d, want 304", target, rec.Code)
	}
	c.checkResponse(t, operations(c.doc)[id], rec)
}

// checkCoverage requires that exactly the named documented statuses were never
// observed.
func (c *contract) checkCoverage(t *testing.T, unreachable ...string) {
	t.Helper()
	var unseen []string
	for id, op := range operations(c.doc) {
		for status := range op.Responses.Map() {
			if key := id + " " + status; !c.seen[key] {
				unseen = append(unseen, key)
			}
		}
	}
	slices.Sort(unseen)
	if !slices.Equal(unseen, unreachable) {
		t.Errorf("documented but not observed = %v, want %v", unseen, unreachable)
	}
}

func TestOpenAPI_ServesDocument(t *testing.T) {
	srv := newTestServer(t)
	if _, err := fs.Stat(srv.openAPI, "openapi/generated/.gitignore"); err != nil {
		t.Errorf("the embedded directory is not where the document is read: %v", err)
	}
	srv.openAPI = fstest.MapFS{"openapi/generated/openapi.json": {Data: []byte(`{"openapi":"3.0.3"}`)}}
	rec := serve(srv, http.MethodGet, "/api/library/v1/openapi.json", "")
	if got := strings.TrimSpace(rec.Body.String()); rec.Code != http.StatusOK || got != `{"openapi":"3.0.3"}` {
		t.Errorf("GET openapi.json = %d %s, want the document", rec.Code, got)
	}
	if rec.Header().Get(headerETag) == "" || rec.Header().Get("Content-Type") != "application/json; charset=utf-8" {
		t.Errorf("GET openapi.json headers = %v", rec.Header())
	}
}

// The embed is emptied, so that the result does not depend on whether the
// document was generated.
func TestOpenAPI_MissingDocument(t *testing.T) {
	embedded := generatedOpenAPI
	t.Cleanup(func() { generatedOpenAPI = embedded })
	generatedOpenAPI = embed.FS{}
	var logs bytes.Buffer
	srv := NewServer(Deps{Workflow: newTestServer(t).deps.Workflow, Logger: slog.New(slog.NewTextHandler(&logs, nil))})
	if got := logs.String(); strings.Count(got, "level=WARN") != 1 || !strings.Contains(got, "make gen-openapi") {
		t.Errorf("startup log = %q, want one warning naming the command", got)
	}
	rec := serve(srv, http.MethodGet, "/api/library/v1/openapi.json", "")
	if rec.Code != http.StatusServiceUnavailable || !strings.Contains(rec.Body.String(), `"kind":"server_not_ready"`) {
		t.Errorf("GET openapi.json = %d %s, want 503 server_not_ready", rec.Code, rec.Body.String())
	}
}
