package workflow_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/oklog/ulid/v2"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/errkind"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/trashfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
	"github.com/wyvernzora/kura/services/library-manager/pkg/api"
)

func (f *applyFixture) write(path, body string) {
	f.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

func (f *applyFixture) onlyTrashEntry() api.TrashEntry {
	f.t.Helper()
	list, err := workflow.TrashList(context.Background(), f.deps, workflow.TrashListInput{Ref: f.ref})
	if err != nil {
		f.t.Fatal(err)
	}
	if list.TotalEntries != 1 {
		f.t.Fatalf("trash = %+v, want one entry", list)
	}
	return list.Series[0].Entries[0]
}

func TestTrashRestore_PutsCompanionsOfStagedTrashBack(t *testing.T) {
	f := newApplyFixture(t)
	rels := []string{"Season 1/old.mkv", "Season 1/old.ass", "Extra/fonts.ass"}
	item := workflow.TrashStageItem{}
	for _, rel := range rels {
		f.write(filepath.Join(f.series, rel), rel)
		sel := selector.Path{Scheme: selector.Series, Relative: rel}
		if item.Path.IsZero() {
			item.Path = sel
		} else {
			item.Companions = append(item.Companions, sel)
		}
	}
	f.stage(workflow.StageInput{Trash: []workflow.TrashStageItem{item}})
	f.mustApply(f.plan())

	entry := f.onlyTrashEntry()
	id := ulid.MustParse(entry.ID)
	raw, err := os.ReadFile(paths.TrashMeta(f.deps.LibRoot, f.ref, entry.ID))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), f.deps.LibRoot) {
		t.Errorf("meta.json holds an absolute path:\n%s", raw)
	}

	out, err := workflow.TrashRestore(context.Background(), f.deps, workflow.TrashRestoreInput{Ref: f.ref, ID: id})
	if err != nil {
		t.Fatalf("TrashRestore: %v", err)
	}
	if want := []string{"series:" + rels[0], "series:" + rels[1], "series:" + rels[2]}; !reflect.DeepEqual(out.Restored, want) {
		t.Errorf("restored = %v, want %v", out.Restored, want)
	}
	for _, rel := range rels {
		if body, err := os.ReadFile(filepath.Join(f.series, rel)); err != nil || string(body) != rel {
			t.Errorf("%s: %q, %v", rel, body, err)
		}
	}
}

// An entry of an older version can hold the absolute path of a companion. It
// does not tell the place: the library can have moved since, here from a path
// that now lies inside the series.
func TestTrashRestore_RefusesAbsoluteCompanionPath(t *testing.T) {
	f := newApplyFixture(t)
	id := ulid.Make()
	if err := trashfile.Write(f.deps.LibRoot, f.ref, trashfile.Meta{
		ID: id, TrashedAt: time.Now(),
		Record: trashfile.Record{
			Path:       "Season 1/old.mkv",
			Companions: []trashfile.Companion{{Path: f.series + "/Season 1/old.ass"}},
		},
	}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"old.mkv", "old.ass"} {
		f.write(paths.TrashMedia(f.deps.LibRoot, f.ref, id.String(), name), name)
	}
	inTrash := "series:" + paths.TrashRel(id.String(), "old.ass")
	before := f.tree()
	if got := f.onlyTrashEntry().Companions[0].Path; got != inTrash {
		t.Errorf("listed companion = %q, want %q", got, inTrash)
	}

	_, err := workflow.TrashRestore(context.Background(), f.deps, workflow.TrashRestoreInput{Ref: f.ref, ID: id})
	if coded, ok := errors.AsType[errkind.Coded](err); !ok || coded.Kind() != errkind.KindConflict {
		t.Fatalf("err = %v, want a conflict", err)
	}
	if msg := err.Error(); !strings.Contains(msg, inTrash) || strings.Contains(msg, f.series) {
		t.Errorf("message = %q, want it to name only the file in trash", msg)
	}
	if after := f.tree(); !reflect.DeepEqual(after, before) {
		t.Errorf("files changed: %v, want %v", after, before)
	}
}
