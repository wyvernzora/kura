package reconcile

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestCheckSources(t *testing.T) {
	series, inbox := t.TempDir(), t.TempDir()
	for _, path := range []string{filepath.Join(series, "active.mkv"), filepath.Join(inbox, "new.mkv")} {
		if err := os.WriteFile(path, nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink("active.mkv", filepath.Join(series, "link.mkv")); err != nil {
		t.Fatal(err)
	}
	move := func(from, to string) Step { return Step{Kind: StepFileMove, From: from, To: to} }
	tests := []struct {
		name  string
		steps []Step
		want  []string
	}{
		{"all present", []Step{move("series:active.mkv", "trash.mkv"), move("inbox:new.mkv", "active.mkv")}, nil},
		{"moved onto itself", []Step{move("series:active.mkv", "active.mkv")}, nil},
		{"recorded symlink overridden in place", []Step{{
			Kind: StepFileMove, From: "series:link.mkv", To: "link.mkv",
			Owner: Owner{Kind: OwnerEpisode, EpisodeIntent: "add"},
		}}, nil},
		{"present and written by an earlier step", []Step{move("inbox:new.mkv", "active.mkv"), move("series:active.mkv", "b.mkv")}, []string{"series:active.mkv"}},
		{"only written by an earlier step", []Step{move("inbox:new.mkv", "a.mkv"), move("series:a.mkv", "b.mkv")}, []string{"series:a.mkv"}},
		{"kept by an earlier step", []Step{move("series:active.mkv", "active.mkv"), move("series:active.mkv", "b.mkv")}, []string{"series:active.mkv"}},
		{"moved away by an earlier step", []Step{move("series:active.mkv", "a.mkv"), move("series:active.mkv", "b.mkv")}, []string{"series:active.mkv"}},
		{"missing and moved onto itself", []Step{move("series:gone.mkv", "gone.mkv")}, []string{"series:gone.mkv"}},
		{"each missing path once, in plan order", []Step{move("inbox:z.mkv", "a.mkv"), move("inbox:y.mkv", "b.mkv"), move("inbox:z.mkv", "c.mkv")}, []string{"inbox:z.mkv", "inbox:y.mkv"}},
		{"absolute extras source", []Step{move(filepath.Join(inbox, "dir", "x.mkv"), "a.mkv")}, []string{"inbox:dir/x.mkv"}},
		{"absolute source outside the inbox", []Step{move(filepath.Join(filepath.Dir(inbox), "old-inbox", "x.mkv"), "a.mkv")}, []string{"x.mkv"}},
		{"directory removal is not a source", []Step{{Kind: StepDirRemove, Path: "inbox:gone"}}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			exec := &executor{deps: Deps{InboxRoot: inbox}, in: ApplyInput{Plan: Plan{Steps: tt.steps}}, seriesDir: series}
			err := exec.checkSources()
			if tt.want == nil {
				if err != nil {
					t.Fatalf("err = %v, want none", err)
				}
				return
			}
			missing, ok := errors.AsType[*SourceMissingError](err)
			if !ok || !reflect.DeepEqual(missing.Paths, tt.want) {
				t.Fatalf("err = %v, want missing %v", err, tt.want)
			}
		})
	}

	if err := os.Mkdir(filepath.Join(series, "dir.mkv"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ name, from, to string }{
		{"symlink added at another path", "series:link.mkv", "a.mkv"},
		{"directory in place of the recorded file", "series:dir.mkv", "dir.mkv"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			step := move(tt.from, tt.to)
			step.Owner = Owner{Kind: OwnerEpisode, EpisodeIntent: "add"}
			exec := &executor{in: ApplyInput{Plan: Plan{Steps: []Step{step}}}, seriesDir: series}
			if err := exec.checkSources(); err == nil || !strings.Contains(err.Error(), tt.from+" is not a regular file") {
				t.Fatalf("err = %v, want it to name %s", err, tt.from)
			}
		})
	}
}

func TestCheckSources_ListsFewPathsAndTheTotal(t *testing.T) {
	var steps []Step
	for i := range 25 {
		steps = append(steps, Step{Kind: StepFileMove, From: fmt.Sprintf("inbox:%02d.mkv", i), To: fmt.Sprintf("%02d.mkv", i)})
	}
	exec := &executor{deps: Deps{InboxRoot: t.TempDir()}, in: ApplyInput{Plan: Plan{Steps: steps}}, seriesDir: t.TempDir()}
	missing, ok := errors.AsType[*SourceMissingError](exec.checkSources())
	if !ok {
		t.Fatal("want a missing source")
	}
	data := missing.Data()
	if paths := data["paths"].([]string); len(paths) != 10 || paths[9] != "inbox:09.mkv" || data["total"] != 25 {
		t.Errorf("data = %v, want the first 10 paths and the total 25", data)
	}
	if msg := missing.Error(); !strings.HasSuffix(msg, "inbox:09.mkv and 15 more") {
		t.Errorf("message = %q, want it to end with the last listed path and the rest", msg)
	}
}

func TestCheckSources_OtherErrorStopsWithoutAbsolutePath(t *testing.T) {
	inbox := t.TempDir()
	if err := os.WriteFile(filepath.Join(inbox, "file"), nil, 0o644); err != nil {
		t.Fatal(err)
	}
	// A path below a regular file fails with ENOTDIR for every user, root
	// included.
	exec := &executor{
		deps:      Deps{InboxRoot: inbox},
		in:        ApplyInput{Plan: Plan{Steps: []Step{{Kind: StepFileMove, From: "inbox:file/x.mkv", To: "x.mkv"}}}},
		seriesDir: t.TempDir(),
	}
	err := exec.checkSources()
	if err == nil {
		t.Fatal("err = nil, want the lstat error")
	}
	if _, ok := errors.AsType[*SourceMissingError](err); ok {
		t.Fatalf("err = %v, want no claim that the file is missing", err)
	}
	if msg := err.Error(); strings.Contains(msg, inbox) || !strings.Contains(msg, "nothing was changed: cannot check inbox:file/x.mkv") {
		t.Fatalf("message = %q", msg)
	}
}
