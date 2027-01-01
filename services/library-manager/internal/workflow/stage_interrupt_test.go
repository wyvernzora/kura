package workflow_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/progress"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// TestStage_InterruptedBatchSavesNothing ends the job context during the last
// probe or a later step, after the first item has replaced a staged record in
// memory.
func TestStage_InterruptedBatchSavesNothing(t *testing.T) {
	isTimeout := func(err error) bool {
		_, ok := errors.AsType[*jobs.JobTimeoutError](err)
		return ok
	}
	for _, tt := range []struct {
		name      string
		lastProbe func(ctx context.Context, reg *jobs.Registry) error
		atExtra   func(reg *jobs.Registry)
		wantErr   func(error) bool
	}{
		{name: "job timeout", lastProbe: func(ctx context.Context, _ *jobs.Registry) error {
			<-ctx.Done()
			return fmt.Errorf("probe: %w", ctx.Err())
		}, wantErr: isTimeout},
		{name: "shutdown, probe fails", lastProbe: func(ctx context.Context, reg *jobs.Registry) error {
			reg.Shutdown(0)
			return fmt.Errorf("probe: %w", ctx.Err())
		}, wantErr: jobs.IsShutdownError},
		{name: "shutdown, probe succeeds", lastProbe: func(_ context.Context, reg *jobs.Registry) error {
			reg.Shutdown(0)
			return nil
		}, wantErr: jobs.IsShutdownError},
		{name: "shutdown during extras", atExtra: func(reg *jobs.Registry) {
			reg.Shutdown(0)
		}, wantErr: jobs.IsShutdownError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			// In the bubble the job deadline passes only once the probe waits for it.
			synctest.Test(t, func(t *testing.T) {
				deps, ref, insp, inboxDir := seedStageDeps(t)
				deps.Jobs = jobs.NewRegistry(context.Background(), jobs.Config{JobTimeout: time.Minute}, nil)
				oldSel := writeInboxMedia(t, inboxDir, "old.mkv", "old")
				newSel := writeInboxMedia(t, inboxDir, "new.mkv", "new")
				lastSel := writeInboxMedia(t, inboxDir, "last.mkv", "last")
				extraSel := writeInboxMedia(t, inboxDir, "extra.mkv", "extra")
				e1, _ := refs.NewEpisode(1, 1)
				e2, _ := refs.NewEpisode(1, 2)
				if _, err := workflow.Stage(context.Background(), deps, workflow.StageInput{
					Ref:      ref,
					Episodes: []workflow.EpisodeStageItem{{Episode: e1, Media: oldSel}},
				}).Wait(context.Background()); err != nil {
					t.Fatalf("seed staged record: %v", err)
				}
				before := readSeriesFile(t, deps, ref)

				insp.probe = func(ctx context.Context, path string) (media.Info, error) {
					if path != lastSel.Resolve(inboxDir) || tt.lastProbe == nil {
						return media.Info{}, nil
					}
					return media.Info{}, tt.lastProbe(ctx, deps.Jobs)
				}
				ctx := progress.With(context.Background(), func(_ context.Context, ev progress.Event) {
					if tt.atExtra != nil && strings.HasPrefix(ev.Message, "Queuing extra") {
						tt.atExtra(deps.Jobs)
					}
				})
				in := workflow.StageInput{
					Ref: ref,
					Episodes: []workflow.EpisodeStageItem{
						{Episode: e1, Media: newSel, Replace: true},
						{Episode: e2, Media: lastSel},
					},
				}
				if tt.atExtra != nil {
					in.Extras = []workflow.ExtraStageItem{{Season: 1, Source: extraSel}}
				}
				_, err := workflow.Stage(ctx, deps, in).Wait(context.Background())
				if !tt.wantErr(err) {
					t.Errorf("err = %v, want the interruption", err)
				}
				if after := readSeriesFile(t, deps, ref); !bytes.Equal(after, before) || !bytes.Contains(after, []byte(oldSel.String())) {
					t.Errorf("series.json changed or lacks the earlier staged record:\nbefore: %s\nafter:  %s", before, after)
				}
			})
		})
	}
}

// TestStage_BadFileIsSkipped is the control: while the job context is alive, a
// failed probe is a skip, even if the probe ran into its own timeout.
func TestStage_BadFileIsSkipped(t *testing.T) {
	for _, tt := range []struct {
		name     string
		probeErr error
	}{
		{"unreadable file", errors.New("not a media file")},
		{"probe's own timeout", fmt.Errorf("timed out: %w", context.DeadlineExceeded)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			deps, ref, insp, inboxDir := seedStageDeps(t)
			deps.Index = indexfile.New(deps.LibRoot, indexfile.Config{BuildOptions: indexfile.DefaultBuildOptions()})
			badSel := writeInboxMedia(t, inboxDir, "bad.mkv", "bad")
			goodSel := writeInboxMedia(t, inboxDir, "good.mkv", "good")
			insp.probe = func(_ context.Context, path string) (media.Info, error) {
				if path == badSel.Resolve(inboxDir) {
					return media.Info{}, tt.probeErr
				}
				return media.Info{}, nil
			}
			e1, _ := refs.NewEpisode(1, 1)
			e2, _ := refs.NewEpisode(1, 2)

			out, err := workflow.Stage(context.Background(), deps, workflow.StageInput{
				Ref: ref,
				Episodes: []workflow.EpisodeStageItem{
					{Episode: e1, Media: badSel},
					{Episode: e2, Media: goodSel},
				},
				Trash: []workflow.TrashStageItem{{Path: selector.Path{Scheme: selector.Series, Relative: "Season 1/gone.mkv"}}},
			}).Wait(context.Background())
			if err != nil {
				t.Fatalf("Stage: %v, want success with skips", err)
			}
			if len(out.Episodes) != 1 || out.Episodes[0].Episode != e2 {
				t.Errorf("applied = %+v, want only %s", out.Episodes, e2)
			}
			if len(out.Skipped) != 2 || out.Skipped[0].Code != "probe_failed" || out.Skipped[1].Code != "stat_failed" {
				t.Errorf("skipped = %+v, want probe_failed and stat_failed", out.Skipped)
			}
			model, err := seriesfile.Load(deps.LibRoot, ref)
			if err != nil {
				t.Fatal(err)
			}
			if model.Episodes[e1].Staged != nil || model.Episodes[e2].Staged == nil {
				t.Errorf("saved episodes = %+v, want only %s staged", model.Episodes, e2)
			}
			if row, ok := deps.Index.GetRow(ref); !ok || !row.Staged {
				t.Errorf("index row = %+v, %v, want staged", row, ok)
			}
		})
	}
}
