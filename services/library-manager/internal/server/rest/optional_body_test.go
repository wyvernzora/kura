package rest

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
)

// postUnsized sends body without a Content-Length, as a chunked request does.
func (f *busyFixture) postUnsized(t *testing.T, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, io.MultiReader(strings.NewReader(body)))
	if req.ContentLength != -1 {
		t.Fatalf("ContentLength = %d, want unknown", req.ContentLength)
	}
	rec := httptest.NewRecorder()
	f.srv.Handler().ServeHTTP(rec, req)
	return rec
}

// An equal scan joins the running one, so joining shows which options the
// server read.
func TestScanOptionsWithoutContentLength(t *testing.T) {
	for _, path := range []string{busySeriesPath + "/scan", "/api/library/v1/scan"} {
		for _, body := range []string{`{"metadataOnly":true}`, `{}`, ``} {
			t.Run(path+" "+body, func(t *testing.T) {
				f := newBusyFixture(t)
				f.hold.Lock()
				defer f.hold.Unlock()
				sized := body
				if sized == "" {
					sized = `{}`
				}
				running := wantAccepted(t, f.post(path, sized))
				if got := wantAccepted(t, f.postUnsized(t, path, body)); got != running {
					t.Fatalf("job = %s, want to join %s", got, running)
				}
				if body == "" {
					if got := wantAccepted(t, f.post(path, body)); got != running {
						t.Fatalf("absent body: job = %s, want to join %s", got, running)
					}
				}
			})
		}
	}
}

// setForeignClaim leaves the claim of an apply on another host, which only a
// forced recover clears.
func setForeignClaim(t *testing.T, f *busyFixture) {
	t.Helper()
	libRoot := f.srv.deps.Workflow.LibRoot
	model, err := seriesfile.Load(libRoot, f.ref)
	if err != nil {
		t.Fatal(err)
	}
	model.InProgress = &coord.Holder{Op: "reconcile_apply", PID: 1, Host: "another-host", Started: time.Now()}
	if err := seriesfile.SaveCAS(libRoot, model, coord.NewMutator("test")); err != nil {
		t.Fatal(err)
	}
}

func TestRecoverOptionsWithoutContentLength(t *testing.T) {
	f := newBusyFixture(t)
	path := busySeriesPath + "/reconcile/recover"
	setForeignClaim(t, f)

	for _, rec := range []*httptest.ResponseRecorder{f.postUnsized(t, path, ``), f.post(path, ``), f.postUnsized(t, path, `{}`)} {
		if rec.Code != http.StatusConflict {
			t.Fatalf("recover without force = %d, want 409, body=%s", rec.Code, rec.Body)
		}
	}
	rec := f.postUnsized(t, path, `{"force":true}`)
	var out struct {
		Cleared bool `json:"cleared"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || rec.Code != http.StatusOK || !out.Cleared {
		t.Fatalf("forced recover = %d, want the claim cleared, body=%s", rec.Code, rec.Body)
	}
}

// The value before the trailing data is complete, so only looking past it
// tells a damaged request from a good one.
func TestOptionsWithTrailingData(t *testing.T) {
	cutOff := iotest.ErrReader(io.ErrUnexpectedEOF)
	f := newBusyFixture(t)
	setForeignClaim(t, f)
	for path, options := range map[string]string{
		busySeriesPath + "/scan":              `{"refresh":true}`,
		"/api/library/v1/scan":                `{"refresh":true}`,
		busySeriesPath + "/reconcile/recover": `{"force":true}`,
	} {
		for name, body := range map[string]io.Reader{
			"garbage":                 strings.NewReader(options + "garbage"),
			"second value":            strings.NewReader(options + options),
			"cut off after the value": io.MultiReader(strings.NewReader(options), cutOff),
			"cut off at the start":    cutOff,
		} {
			rec := httptest.NewRecorder()
			f.srv.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodPost, path, body))
			if rec.Code != http.StatusBadRequest {
				t.Errorf("%s, %s = %d, want 400, body=%s", path, name, rec.Code, rec.Body)
			}
		}
		if rec := f.postUnsized(t, path, options+" \n"); rec.Code == http.StatusBadRequest {
			t.Errorf("%s with trailing white space = 400, body=%s", path, rec.Body)
		}
	}
}

func TestMalformedOptionsWithoutContentLength(t *testing.T) {
	f := newBusyFixture(t)
	for _, path := range []string{busySeriesPath + "/scan", "/api/library/v1/scan", busySeriesPath + "/reconcile/recover"} {
		for _, body := range []string{`{"unknown":true}`, `{"force":`, `nonsense`, ` `} {
			for name, rec := range map[string]*httptest.ResponseRecorder{"sized": f.post(path, body), "unsized": f.postUnsized(t, path, body)} {
				if rec.Code != http.StatusBadRequest {
					t.Errorf("%s %s %q = %d, want 400, body=%s", name, path, body, rec.Code, rec.Body)
				}
			}
		}
	}
	if n := len(f.started); n != 0 {
		t.Errorf("started jobs = %d, want none", n)
	}
}
