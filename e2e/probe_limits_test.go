//go:build e2e

package e2e_test

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	tcexec "github.com/testcontainers/testcontainers-go/exec"
)

// testProbeLimits stages and scans with the real mediainfo and then starts
// ordinary commands in its place, in the running library container and with the
// private mode of the service, so that the limits are those of the service.
func testProbeLimits(t *testing.T) {
	stack := startProductStack(t)
	session := connectMCP(t, stack.gatewayURL)
	addSeries(t, session)
	copyMediaFixture(t, stack)
	selected := "/inbox/" + inboxMedia
	for name, mode := range map[string]os.FileMode{"sibling.mkv": 0o644, "unreadable.mkv": 0} {
		raw, err := os.ReadFile(filepath.Join(stack.inboxRoot, inboxMedia))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(stack.inboxRoot, name), raw, 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(filepath.Join(stack.inboxRoot, name), mode); err != nil {
			t.Fatal(err)
		}
	}

	// The name of the library file says nothing about its content.
	season := "/library/" + productDir + "/Season 1"
	stack.wantRun(t, "", "mkdir", "-p", season)
	stack.wantRun(t, "", "cp", selected, season+"/"+productDir+" - S01E01.mkv")
	var scanned struct {
		Synced []struct{ Status, Resolution string } `json:"synced"`
	}
	stack.jobResult(t, callAndWait(t, session, "scan_series", map[string]any{"ref": productRef}), &scanned)
	if len(scanned.Synced) != 1 || scanned.Synced[0].Status != "added" || scanned.Synced[0].Resolution != "1920x1080" {
		t.Errorf("scan = %+v, want one added episode, 1920x1080", scanned)
	}

	type stageResult struct {
		Episodes []struct {
			Record struct{ File, Codec, Dimensions string } `json:"record"`
		} `json:"episodes"`
		Extras  []struct{ Path string }               `json:"extras"`
		Skipped []struct{ Path, Code, Reason string } `json:"skipped"`
	}
	var good stageResult
	stack.jobResult(t, callAndWait(t, session, "stage_series_media", map[string]any{
		"ref":      productRef,
		"episodes": []any{map[string]any{"episode": "S01E01", "media": "inbox:" + inboxMedia, "replace": true}},
	}), &good)
	if len(good.Episodes) != 1 || good.Episodes[0].Record.Dimensions != "1920x1080" || good.Episodes[0].Record.Codec != "H.264" {
		t.Errorf("stage = %+v, want one episode, 1920x1080 H.264", good)
	}

	before := callTool(t, session, "get_series", map[string]any{"ref": productRef})["seasons"]
	var mixed stageResult
	answer := stack.jobResult(t, callAndWait(t, session, "stage_series_media", map[string]any{
		"ref":      productRef,
		"episodes": []any{map[string]any{"episode": "S01E01", "media": "inbox:unreadable.mkv", "replace": true}},
		"extras":   []any{map[string]any{"season": 1, "source": "inbox:sibling.mkv"}},
	}), &mixed)
	if len(mixed.Episodes) != 0 || len(mixed.Skipped) != 1 ||
		mixed.Skipped[0].Path != "inbox:unreadable.mkv" || mixed.Skipped[0].Code != "probe_failed" {
		t.Errorf("batch = %+v, want inbox:unreadable.mkv skipped as probe_failed", mixed)
	}
	if len(mixed.Extras) != 1 || mixed.Extras[0].Path != "inbox:sibling.mkv" {
		t.Errorf("batch = %+v, want the extra staged", mixed)
	}
	if strings.Contains(answer, "/inbox") || strings.Contains(answer, "/library") {
		t.Errorf("answer holds a container path: %s", answer)
	}
	after := callTool(t, session, "get_series", map[string]any{"ref": productRef})["seasons"]
	if !strings.Contains(mustJSON(t, before), inboxMedia) || !reflect.DeepEqual(before, after) {
		t.Errorf("records of the skipped episode changed:\nbefore: %v\nafter:  %v", before, after)
	}

	limits := []string{"kura-library-manager", "restricted-probe", selected}
	stack.wantRun(t, selected, append(limits, "/usr/bin/sha256sum", selected)...)
	for _, tt := range []struct {
		name    string
		command []string
		control []string // defaults to command
		want    string   // in the output of the control
	}{
		{name: "read beside it", command: []string{"/usr/bin/sha256sum", "/inbox/sibling.mkv"}, want: "/inbox/sibling.mkv"},
		// touch would also open the file for reading.
		{name: "write", command: []string{"/bin/cp", selected, "/inbox/written"}},
		{name: "TCP connect", command: []string{"/usr/bin/wget", "-q", "-O", "-", "http://127.0.0.1:8080/healthz"}, want: "ok"},
		{
			name:    "TCP bind",
			command: []string{"/usr/bin/nc", "-l", "-p", "18099", "-w", "5"},
			control: []string{"sh", "-c", "echo served | nc -l -p 18099 & sleep 1; nc 127.0.0.1 18099 </dev/null"},
			want:    "served",
		},
	} {
		code, output := stack.run(t, append(limits, tt.command...)...)
		if code == 0 || !strings.Contains(output, "Permission denied") {
			t.Errorf("%s under the limits: exit %d, %q, want Permission denied", tt.name, code, output)
		}
		if tt.control == nil {
			tt.control = tt.command
		}
		stack.wantRun(t, tt.want, tt.control...)
	}
}

// run executes a command in the library container as the user of the service.
func (s *productStack) run(t *testing.T, command ...string) (code int, output string) {
	t.Helper()
	code, reader, err := s.library.Exec(s.ctx, command, tcexec.Multiplexed())
	if err != nil {
		t.Fatalf("exec %q: %v", command, err)
	}
	raw, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read output of %q: %v", command, err)
	}
	return code, string(raw)
}

func (s *productStack) wantRun(t *testing.T, want string, command ...string) {
	t.Helper()
	if code, output := s.run(t, command...); code != 0 || !strings.Contains(output, want) {
		t.Fatalf("%q: exit %d, %q, want success with %q", command, code, output, want)
	}
}

// jobResult decodes the result of a finished job and returns the whole answer.
func (s *productStack) jobResult(t *testing.T, jobID string, out any) string {
	t.Helper()
	var job map[string]any
	getJSON(t, s.gatewayURL+"/api/library/v1/jobs/"+jobID, &job)
	if err := json.Unmarshal([]byte(mustJSON(t, job["result"])), out); err != nil {
		t.Fatalf("decode result of job %s: %v", jobID, err)
	}
	return mustJSON(t, job)
}

func callAndWait(t *testing.T, session *mcpsdk.ClientSession, name string, arguments map[string]any) string {
	t.Helper()
	jobID := callJobTool(t, session, name, arguments)
	waitJob(t, session, jobID)
	return jobID
}

func mustJSON(t *testing.T, value any) string {
	t.Helper()
	raw, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}
