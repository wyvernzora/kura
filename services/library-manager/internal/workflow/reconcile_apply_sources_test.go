package workflow_test

import (
	"context"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/errkind"
	"github.com/wyvernzora/kura/services/library-manager/internal/provider"
	"github.com/wyvernzora/kura/services/library-manager/internal/reconcile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/planfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// applyFixture drives Stage, PlanReconcile and ApplyReconcile against one
// series with the slots S01E01 and S01E02.
type applyFixture struct {
	t      *testing.T
	deps   workflow.Deps
	ref    refs.Series
	inbox  string
	series string
	e1, e2 refs.Episode
}

func newApplyFixture(t *testing.T) *applyFixture {
	t.Helper()
	deps, ref, _, inbox := seedStageDeps(t)
	deps.Index = indexfile.New(deps.LibRoot, indexfile.Config{BuildOptions: indexfile.DefaultBuildOptions()})
	e1, _ := refs.NewEpisode(1, 1)
	e2, _ := refs.NewEpisode(1, 2)
	return &applyFixture{t: t, deps: deps, ref: ref, inbox: inbox, series: paths.SeriesDir(deps.LibRoot, ref), e1: e1, e2: e2}
}

func (f *applyFixture) inboxFile(rel string) selector.Path {
	f.t.Helper()
	return writeInboxMedia(f.t, f.inbox, rel, rel)
}

func (f *applyFixture) stage(in workflow.StageInput) {
	f.t.Helper()
	in.Ref = f.ref
	out, err := workflow.Stage(context.Background(), f.deps, in).Wait(context.Background())
	if err != nil {
		f.t.Fatalf("Stage: %v", err)
	}
	if len(out.Skipped) != 0 {
		f.t.Fatalf("Stage skipped %+v", out.Skipped)
	}
}

func (f *applyFixture) plan() string {
	f.t.Helper()
	plan, err := workflow.PlanReconcile(context.Background(), f.deps, workflow.PlanReconcileInput{Ref: f.ref})
	if err != nil {
		f.t.Fatalf("PlanReconcile: %v", err)
	}
	return plan.Token
}

func (f *applyFixture) apply(token string) (reconcile.ApplyResult, error) {
	return workflow.ApplyReconcile(context.Background(), f.deps, workflow.ApplyReconcileInput{Ref: f.ref, Token: token}).Wait(context.Background())
}

func (f *applyFixture) mustApply(token string) {
	f.t.Helper()
	if _, err := f.apply(token); err != nil {
		f.t.Fatalf("ApplyReconcile: %v", err)
	}
}

// installE1 puts a first file with its subtitle into S01E01.
func (f *applyFixture) installE1() {
	f.t.Helper()
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{
		Episode: f.e1, Media: f.inboxFile("v1.mkv"), Source: "WebRip",
		Companions: []selector.Path{f.inboxFile("v1.srt")},
	}}})
	f.mustApply(f.plan())
}

// tree maps every path under the library and the inbox to its content. The
// plan logs are left out: a failed apply adds its failure there.
func (f *applyFixture) tree() map[string]string {
	f.t.Helper()
	planLogs := filepath.Join(f.series, ".kura", "reconcile") + string(filepath.Separator)
	out := map[string]string{}
	for _, root := range []string{f.deps.LibRoot, f.inbox} {
		err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err != nil || strings.HasPrefix(path, planLogs) {
				return err
			}
			if d.Type().IsRegular() {
				body, err := os.ReadFile(path)
				out[path] = string(body)
				return err
			}
			out[path] = d.Type().String()
			return nil
		})
		if err != nil {
			f.t.Fatal(err)
		}
	}
	return out
}

// wantUnchanged applies token, checks that it failed and changed nothing, and
// returns the error.
func (f *applyFixture) wantUnchanged(token string) error {
	f.t.Helper()
	before := f.tree()
	if _, ok := before[filepath.Join(f.deps.LibRoot, ".kura", "index.jsonl")]; !ok {
		f.t.Fatal("the fixture has no library index to watch")
	}
	result, err := f.apply(token)
	if after := f.tree(); !maps.Equal(before, after) {
		f.t.Errorf("apply changed files:\nbefore %q\nafter  %q", before, after)
	}
	if err == nil || !strings.Contains(err.Error(), "nothing was changed") {
		f.t.Fatalf("err = %v, want it to say that nothing was changed", err)
	}
	if result.FailedStep != nil || result.AppliedSteps != 0 {
		f.t.Errorf("result = %+v, want no step attempted", result)
	}
	return err
}

// wantRefused applies token and checks that it changed nothing and named
// exactly the given paths.
func (f *applyFixture) wantRefused(token string, missing ...string) {
	f.t.Helper()
	err := f.wantUnchanged(token)
	coded, ok := errors.AsType[errkind.Coded](err)
	if !ok || coded.Kind() != errkind.KindNotFound {
		f.t.Fatalf("err = %v, want a not_found error", err)
	}
	if got := coded.Data()["paths"]; !reflect.DeepEqual(got, missing) {
		f.t.Errorf("data.paths = %v, want %v", got, missing)
	}
	log, err := os.ReadFile(filepath.Join(f.series, ".kura", "reconcile", token+".jsonl"))
	if err != nil {
		f.t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(log)), "\n")
	if last := lines[len(lines)-1]; !strings.Contains(last, `"status":"failure"`) || !strings.Contains(last, missing[0]) {
		f.t.Errorf("last log line = %s, want the failure", last)
	}
}

func (f *applyFixture) active(ep refs.Episode) string {
	f.t.Helper()
	model, err := seriesfile.Load(f.deps.LibRoot, f.ref)
	if err != nil {
		f.t.Fatal(err)
	}
	record := model.Episodes[ep].Active
	if record == nil {
		return ""
	}
	body, err := os.ReadFile(record.Path)
	if err != nil {
		f.t.Fatal(err)
	}
	return string(body)
}

func TestApplyReconcile_MissingSourceChangesNothing(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	e2 := f.inboxFile("e2.mkv")
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{
		{Episode: f.e1, Media: f.inboxFile("v2.mkv"), Source: "BluRay", Replace: true},
		{Episode: f.e2, Media: e2, Source: "WebRip"},
	}})
	token := f.plan()
	if err := os.Remove(e2.Resolve(f.inbox)); err != nil {
		t.Fatal(err)
	}

	f.wantRefused(token, "inbox:e2.mkv")
	if got := f.active(f.e1); got != "v1.mkv" {
		t.Fatalf("S01E01 = %q, want the old file", got)
	}

	f.inboxFile("e2.mkv")
	f.mustApply(token)
	if e1, e2 := f.active(f.e1), f.active(f.e2); e1 != "v2.mkv" || e2 != "e2.mkv" {
		t.Fatalf("after the retry S01E01 = %q, S01E02 = %q", e1, e2)
	}
	_, err := f.apply(token)
	if _, ok := errors.AsType[*reconcile.PlanAlreadyAppliedError](err); !ok {
		t.Fatalf("third apply = %v, want the plan to count as applied", err)
	}
}

// A step that fails later leaves the replacement in place and the old
// metadata behind it. Planning again then replaces the good file with an
// inbox file that is gone.
func TestApplyReconcile_AfterPartialApplyKeepsReplacement(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{
		{Episode: f.e1, Media: f.inboxFile("v2.mkv"), Source: "WebRip", Replace: true},
		{Episode: f.e2, Media: f.inboxFile("e2.mkv"), Source: "WebRip"},
	}})
	blocker := filepath.Join(f.series, "Season 1", "Show A - S01E02 (WebRip UnknownResolution).mkv")
	if err := os.WriteFile(blocker, []byte("in the way"), 0o644); err != nil {
		t.Fatal(err)
	}
	result, err := f.apply(f.plan())
	if _, ok := errors.AsType[*reconcile.ApplyStepError](err); !ok || result.FailedStep == nil || result.AppliedSteps == 0 {
		t.Fatalf("first apply = %+v, %v; want a partial apply", result, err)
	}
	if got := f.active(f.e1); got != "v2.mkv" {
		t.Fatalf("S01E01 = %q, want the replacement", got)
	}
	if err := os.Remove(blocker); err != nil {
		t.Fatal(err)
	}

	// The recorded subtitle went to trash with the old file.
	f.wantRefused(f.plan(), "series:Season 1/Show A - S01E01 (WebRip UnknownResolution).srt", "inbox:v2.mkv")
	if got := f.active(f.e1); got != "v2.mkv" {
		t.Fatalf("S01E01 = %q, want the replacement to stay", got)
	}
}

func TestApplyReconcile_NamesEveryMissingSource(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	season := filepath.Join(f.series, "Season 1")
	if err := os.WriteFile(filepath.Join(f.series, "old.mkv"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	media, srt, extras := f.inboxFile("v2.mkv"), f.inboxFile("v2.srt"), writeInboxDir(t, f.inbox, "extras")
	f.inboxFile("extras/nested/a.mkv")
	f.stage(workflow.StageInput{
		Episodes: []workflow.EpisodeStageItem{{Episode: f.e1, Media: media, Source: "BluRay", Companions: []selector.Path{srt}, Replace: true}},
		Trash:    []workflow.TrashStageItem{{Path: selector.Path{Scheme: selector.Series, Relative: "old.mkv"}}},
		Extras:   []workflow.ExtraStageItem{{Season: 1, Source: extras}},
	})
	token := f.plan()
	for _, path := range []string{
		filepath.Join(f.series, "old.mkv"),
		filepath.Join(season, "Show A - S01E01 (WebRip UnknownResolution).srt"),
		srt.Resolve(f.inbox),
		filepath.Join(extras.Resolve(f.inbox), "nested", "a.mkv"),
	} {
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	}
	f.wantRefused(token,
		"series:old.mkv",
		"series:Season 1/Show A - S01E01 (WebRip UnknownResolution).srt",
		"inbox:v2.srt",
		"inbox:extras/nested/a.mkv",
	)
}

// Two staged entries can claim one file. The first step takes it, so the
// second has no source although the file is there when apply starts.
func TestApplyReconcile_SourceTakenByEarlierStep(t *testing.T) {
	f := newApplyFixture(t)
	dir := writeInboxDir(t, f.inbox, "release")
	f.stage(workflow.StageInput{
		Episodes: []workflow.EpisodeStageItem{{Episode: f.e1, Media: f.inboxFile("release/e1.mkv")}},
		Extras:   []workflow.ExtraStageItem{{Season: 1, Source: dir}},
	})
	f.wantRefused(f.plan(), "inbox:release/e1.mkv")
}

// A source that an earlier step keeps or writes would give two episodes the
// same media.
func TestApplyReconcile_SourceAtCanonicalPathOfAnotherEpisode(t *testing.T) {
	canonical := selector.Path{Scheme: selector.Series, Relative: "Season 1/Show A - S01E01 (WebRip UnknownResolution).mkv"}
	for _, tt := range []struct {
		name  string
		media func(f *applyFixture) selector.Path
		then  func(path string) error
	}{
		{"both staged from it", func(*applyFixture) selector.Path { return canonical }, func(string) error { return nil }},
		{"written over it", func(f *applyFixture) selector.Path { return f.inboxFile("e1.mkv") }, func(string) error { return nil }},
		{"written over it after it was removed", func(f *applyFixture) selector.Path { return f.inboxFile("e1.mkv") }, os.Remove},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newApplyFixture(t)
			f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{Episode: f.e2, Media: f.inboxFile("old2.mkv"), Source: "WebRip"}}})
			f.mustApply(f.plan())
			untracked := canonical.Resolve(f.series)
			if err := os.WriteFile(untracked, []byte("untracked"), 0o644); err != nil {
				t.Fatal(err)
			}
			f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{
				{Episode: f.e1, Media: tt.media(f), Source: "WebRip"},
				{Episode: f.e2, Media: canonical, Source: "BluRay", Replace: true},
			}})
			token := f.plan()
			if err := tt.then(untracked); err != nil {
				t.Fatal(err)
			}
			f.wantRefused(token, canonical.String())
			if got := f.active(f.e2); got != "old2.mkv" {
				t.Fatalf("S01E02 = %q, want the old file", got)
			}
		})
	}
}

func TestApplyReconcile_StagedSymlinkChangesNothing(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	link := f.inboxFile("v2.mkv")
	if err := os.Rename(link.Resolve(f.inbox), filepath.Join(f.inbox, "target.mkv")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("target.mkv", link.Resolve(f.inbox)); err != nil {
		t.Fatal(err)
	}
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{Episode: f.e1, Media: link, Source: "BluRay", Replace: true}}})
	if err := f.wantUnchanged(f.plan()); !strings.Contains(err.Error(), "inbox:v2.mkv is not a regular file") {
		t.Fatalf("err = %v, want it to name the symlink", err)
	}
	if got := f.active(f.e1); got != "v1.mkv" {
		t.Fatalf("S01E01 = %q, want the old file", got)
	}
}

// A replacement whose staged file is a link to the file it replaces. The link
// has the new name already, so its own move does nothing.
func TestApplyReconcile_LinkToReplacedFileChangesNothing(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	link := selector.Path{Scheme: selector.Series, Relative: "Season 1/Show A - S01E01 (BluRay UnknownResolution).mkv"}
	if err := os.Symlink("Show A - S01E01 (WebRip UnknownResolution).mkv", link.Resolve(f.series)); err != nil {
		t.Fatal(err)
	}
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{Episode: f.e1, Media: link, Source: "BluRay", Replace: true}}})
	if err := f.wantUnchanged(f.plan()); !strings.Contains(err.Error(), link.String()+" is not a regular file") {
		t.Fatalf("err = %v, want it to name the link", err)
	}
	if got := f.active(f.e1); got != "v1.mkv" {
		t.Fatalf("S01E01 = %q, want the old file", got)
	}
}

// A refused apply leaves the snapshot, and so the saved plan, as it was. A scan
// gives a new token, and with it a plan for the files as they are now.
func TestPlanReconcile_ScanAfterRefusedApply(t *testing.T) {
	f := newApplyFixture(t)
	f.deps.Provider = func() (provider.Source, error) { return stubSource{}, nil }
	dir := writeInboxDir(t, f.inbox, "extras")
	f.inboxFile("extras/keep.mkv")
	gone := f.inboxFile("extras/gone.mkv")
	f.stage(workflow.StageInput{Extras: []workflow.ExtraStageItem{{Season: 1, Source: dir}}})
	old := f.plan()
	if err := os.Remove(gone.Resolve(f.inbox)); err != nil {
		t.Fatal(err)
	}
	f.wantRefused(old, "inbox:extras/gone.mkv")
	if again := f.plan(); again != old {
		t.Fatalf("token = %s without a scan, want %s", again, old)
	}
	f.wantRefused(old, "inbox:extras/gone.mkv")

	if _, err := workflow.Scan(context.Background(), f.deps, workflow.ScanInput{Ref: f.ref}).Wait(context.Background()); err != nil {
		t.Fatalf("Scan: %v", err)
	}
	token := f.plan()
	if token == old {
		t.Fatal("the scan kept the token")
	}
	_, err := f.apply(old)
	if _, ok := errors.AsType[reconcile.StaleSnapshotError](err); !ok {
		t.Fatalf("old token = %v, want a stale snapshot", err)
	}
	f.mustApply(token)
	if _, err := os.Stat(filepath.Join(f.series, "Season 1", "Extra", "extras", "keep.mkv")); err != nil {
		t.Fatal(err)
	}
}

func TestApply_CancelledDuringCheckChangesNothing(t *testing.T) {
	f := newApplyFixture(t)
	f.installE1()
	f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{Episode: f.e1, Media: f.inboxFile("v2.mkv"), Source: "BluRay", Replace: true}}})
	token := f.plan()
	plan, _, err := planfile.ReadPlan(f.deps.LibRoot, f.ref, token)
	if err != nil {
		t.Fatal(err)
	}
	log, err := planfile.OpenLog(f.deps.LibRoot, f.ref, token)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	before := f.tree()
	_, err = reconcile.Apply(ctx, reconcile.Deps{
		LibRoot:     f.deps.LibRoot,
		InboxRoot:   f.inbox,
		Coordinator: f.deps.Coordinator,
		// Apply reads the clock after it has the series lock.
		Now: func() time.Time { cancel(); return time.Now() },
	}, reconcile.ApplyInput{Ref: f.ref, Plan: plan, Log: log, LogStop: log.Close})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	if after := f.tree(); !maps.Equal(before, after) {
		t.Errorf("apply changed files:\nbefore %q\nafter  %q", before, after)
	}
	f.mustApply(token)
}

func TestApplyReconcile_InPlaceOverrideAndReplacedCompanions(t *testing.T) {
	for _, tt := range []struct{ name, source string }{
		{"same name", "WebRip"},
		{"new name", "BluRay"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newApplyFixture(t)
			f.installE1()
			f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{
				Episode: f.e1,
				Media:   selector.Path{Scheme: selector.Series, Relative: "Season 1/Show A - S01E01 (WebRip UnknownResolution).mkv"},
				Source:  tt.source,
			}}})
			f.mustApply(f.plan())
			if got := f.active(f.e1); got != "v1.mkv" {
				t.Fatalf("S01E01 = %q after the in-place override", got)
			}

			f.stage(workflow.StageInput{Episodes: []workflow.EpisodeStageItem{{
				Episode: f.e1, Media: f.inboxFile("v2.mkv"), Source: tt.source, Replace: true,
				Companions: []selector.Path{f.inboxFile("v2.srt")},
			}}})
			f.mustApply(f.plan())
			if got := f.active(f.e1); got != "v2.mkv" {
				t.Fatalf("S01E01 = %q after the replacement", got)
			}
		})
	}
}
