package workflow_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/refs"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
	"github.com/wyvernzora/kura/services/library-manager/internal/domain/series"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/mediainfo"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/paths"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/seriesfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

// scriptInspector returns the real inspector with a shell script in place of
// mediainfo. In the script $3 is the media path.
func scriptInspector(t *testing.T, body string) mediainfo.Inspector {
	t.Helper()
	command := filepath.Join(t.TempDir(), "mediainfo")
	if err := os.WriteFile(command, []byte("#!/bin/sh\n"+body+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	return mediainfo.Inspector{Command: command}
}

func loadEpisode(t *testing.T, deps workflow.Deps, ref refs.Series, episode refs.Episode) series.Episode {
	t.Helper()
	model, err := seriesfile.Load(deps.LibRoot, ref)
	if err != nil {
		t.Fatal(err)
	}
	return model.Episodes[episode]
}

func TestStage_SkipsWhatWasNotProbed(t *testing.T) {
	const noTracks = "mediainfo reported nothing about the file; it may be unreadable"
	for _, bad := range []struct {
		name, script string
		timeout      time.Duration
		command      string
		err          error // of the probe, in place of a command
		wantReason   string
		wantExit     string
	}{
		{name: "error", script: `echo untrusted-out; echo "untrusted-err $3" >&2; exit 3`, wantReason: "the probe failed", wantExit: "exit status 3"},
		{name: "no JSON", script: `echo untrusted-out`, wantReason: "the probe failed"},
		{name: "timeout", script: `echo untrusted-out; exec sleep 20`, timeout: 100 * time.Millisecond, wantReason: "the probe timed out"},
		{name: "missing command", command: "kura-no-such-mediainfo", wantReason: "the mediainfo command is missing"},
		{
			name:       "no limits",
			err:        &mediainfo.RestrictionError{Inner: errors.New("untrusted-err")},
			wantReason: "mediainfo could not be started under its file and TCP limits",
		},
		{name: "null media", script: `echo '{"creatingLibrary":{"name":"untrusted-out"},"media":null}'`, wantReason: noTracks},
	} {
		for _, shape := range []struct {
			name           string
			batch, replace bool
		}{
			{name: "alone"},
			{name: "alone replace", replace: true},
			{name: "batch", batch: true},
			{name: "batch replace", batch: true, replace: true},
		} {
			t.Run(bad.name+"/"+shape.name, func(t *testing.T) {
				deps, ref, insp, inboxDir := seedStageDeps(t)
				var log bytes.Buffer
				deps.Logger = slog.New(slog.NewTextHandler(&log, nil))
				badSel := writeInboxMedia(t, inboxDir, "bad.mkv", "bad")
				badInspector := scriptInspector(t, bad.script)
				badInspector.Timeout = bad.timeout
				if bad.command != "" {
					badInspector.Command = bad.command
				}
				insp.probe = func(ctx context.Context, path string) (media.Info, error) {
					if path == badSel.Resolve(inboxDir) {
						if bad.err != nil {
							return media.Info{}, bad.err
						}
						return badInspector.Inspect(ctx, path)
					}
					return media.Info{Resolution: "1920x1080"}, nil
				}

				first, _ := refs.NewEpisode(1, 1)
				middle, _ := refs.NewEpisode(1, 2)
				last, _ := refs.NewEpisode(1, 3)
				seedOccupiedEpisode(t, deps, ref, middle, last, shape.replace)
				before := loadEpisode(t, deps, ref, middle)

				items := []workflow.EpisodeStageItem{{Episode: middle, Media: badSel, Replace: shape.replace}}
				if shape.batch {
					items = []workflow.EpisodeStageItem{
						{Episode: first, Media: writeInboxMedia(t, inboxDir, "first.mkv", "first")},
						items[0],
						{Episode: last, Media: writeInboxMedia(t, inboxDir, "last.mkv", "last")},
					}
				}
				out, err := workflow.Stage(context.Background(), deps, workflow.StageInput{Ref: ref, Episodes: items}).Wait(context.Background())
				if err != nil {
					t.Fatalf("Stage: %v", err)
				}

				if after := loadEpisode(t, deps, ref, middle); !reflect.DeepEqual(after, before) {
					t.Errorf("records of the skipped episode changed:\nbefore: %+v\nafter:  %+v", before, after)
				}
				for _, episode := range []refs.Episode{first, last} {
					if staged := loadEpisode(t, deps, ref, episode).Staged != nil; staged != shape.batch {
						t.Errorf("%s staged = %t, want %t", episode, staged, shape.batch)
					}
				}
				if len(out.Skipped) != 1 {
					t.Fatalf("skipped = %+v, want one", out.Skipped)
				}
				skip := out.Skipped[0]
				if skip.Kind != "episode" || skip.Path != badSel.String() || skip.Code != "probe_failed" || skip.Reason != bad.wantReason {
					t.Errorf("skip = %+v, want probe_failed for %s, reason %q", skip, badSel, bad.wantReason)
				}
				answer, err := json.Marshal(out)
				if err != nil {
					t.Fatal(err)
				}
				for where, text := range map[string]string{"answer": string(answer), "log": log.String()} {
					for _, secret := range []string{inboxDir, deps.LibRoot, "untrusted"} {
						if strings.Contains(text, secret) {
							t.Errorf("%s holds %q: %s", where, secret, text)
						}
					}
				}
				if strings.Count(log.String(), "\n") != 1 ||
					!strings.Contains(log.String(), "level=WARN") ||
					!strings.Contains(log.String(), badSel.String()) ||
					!strings.Contains(log.String(), bad.wantReason) ||
					strings.Contains(log.String(), "exit=") != (bad.wantExit != "") ||
					!strings.Contains(log.String(), bad.wantExit) {
					t.Errorf("log = %q, want one warning with %s, %q and exit %q", log.String(), badSel, bad.wantReason, bad.wantExit)
				}
			})
		}
	}
}

// seedOccupiedEpisode adds last to the spine and, if occupied, gives middle an
// active and a staged record.
func seedOccupiedEpisode(t *testing.T, deps workflow.Deps, ref refs.Series, middle, last refs.Episode, occupied bool) {
	t.Helper()
	model, err := seriesfile.Load(deps.LibRoot, ref)
	if err != nil {
		t.Fatal(err)
	}
	model.Episodes[last] = series.Episode{}
	if occupied {
		active := writeMedia(t, paths.SeriesDir(deps.LibRoot, ref), "Season 1/active.mkv", "active")
		if err := model.SetActive(middle, media.Record{Path: active, Size: 6, Companions: []media.Companion{}}); err != nil {
			t.Fatal(err)
		}
		if err := model.SetStaged(middle, media.Record{Path: "inbox:earlier.mkv", Size: 7, Companions: []media.Companion{}}); err != nil {
			t.Fatal(err)
		}
	}
	if err := seriesfile.SaveCAS(deps.LibRoot, model, coord.NewMutator("seed_occupied")); err != nil {
		t.Fatal(err)
	}
}

func TestStage_GeneralTrackAloneStages(t *testing.T) {
	deps, ref, _, inboxDir := seedStageDeps(t)
	deps.Inspector = scriptInspector(t, `echo '{"media":{"track":[{"@type":"General"}]}}'`)
	episode, _ := refs.NewEpisode(1, 1)
	out, err := workflow.Stage(context.Background(), deps, workflow.StageInput{
		Ref:      ref,
		Episodes: []workflow.EpisodeStageItem{{Episode: episode, Media: writeInboxMedia(t, inboxDir, "a.mkv", "a")}},
	}).Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Episodes) != 1 || len(out.Skipped) != 0 || loadEpisode(t, deps, ref, episode).Staged == nil {
		t.Errorf("result = %+v, want the episode staged", out)
	}
}

func TestStage_UnreadableCompanionIsNamedBySelector(t *testing.T) {
	deps, ref, insp, inboxDir := seedStageDeps(t)
	video := writeInboxMedia(t, inboxDir, "a.mkv", "a")
	companion := writeInboxMedia(t, inboxDir, "a.ass", "subs")
	// The companion passes validation and is gone when its facts are read.
	insp.probe = func(context.Context, string) (media.Info, error) {
		return media.Info{}, os.Remove(companion.Resolve(inboxDir))
	}
	episode, _ := refs.NewEpisode(1, 1)
	out, err := workflow.Stage(context.Background(), deps, workflow.StageInput{
		Ref:      ref,
		Episodes: []workflow.EpisodeStageItem{{Episode: episode, Media: video, Companions: []selector.Path{companion}}},
	}).Wait(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(out.Skipped) != 1 || out.Skipped[0].Code != "probe_failed" || out.Skipped[0].Path != video.String() ||
		out.Skipped[0].Reason != "companion inbox:a.ass could not be read" {
		t.Errorf("skipped = %+v, want probe_failed that names inbox:a.ass", out.Skipped)
	}
}

// The end of the job must not look like a bad file, in the log either.
func TestStage_EndOfJobIsNoSkip(t *testing.T) {
	deps, ref, insp, inboxDir := seedStageDeps(t)
	var log bytes.Buffer
	deps.Logger = slog.New(slog.NewTextHandler(&log, nil))
	before := readSeriesFile(t, deps, ref)
	insp.probe = func(context.Context, string) (media.Info, error) {
		deps.Jobs.Shutdown(0)
		return media.Info{NoTracks: true}, nil
	}
	episode, _ := refs.NewEpisode(1, 1)
	_, err := workflow.Stage(context.Background(), deps, workflow.StageInput{
		Ref:      ref,
		Episodes: []workflow.EpisodeStageItem{{Episode: episode, Media: writeInboxMedia(t, inboxDir, "a.mkv", "a")}},
	}).Wait(context.Background())
	if !jobs.IsShutdownError(err) {
		t.Errorf("err = %v, want the shutdown", err)
	}
	if after := readSeriesFile(t, deps, ref); !bytes.Equal(after, before) {
		t.Errorf("series.json changed:\nbefore: %s\nafter:  %s", before, after)
	}
	if log.Len() != 0 {
		t.Errorf("log = %q, want nothing", log.String())
	}
}
