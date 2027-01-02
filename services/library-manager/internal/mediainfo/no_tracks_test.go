package mediainfo

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/media"
)

func TestParseJSONMarksDocumentWithoutTracks(t *testing.T) {
	for doc, want := range map[string]bool{
		`{"media":{"track":[{"@type":"  "}]}}`:                     true,
		`{"creatingLibrary":{"name":"MediaInfoLib"},"media":null}`: true,
		`{}`:                                     true,
		`null`:                                   true,
		`{"media":{}}`:                           true,
		`{"media":{"track":null}}`:               true,
		`{"media":{"track":[]}}`:                 true,
		`{"media":{"track":[null]}}`:             true,
		`{"media":{"track":[{}]}}`:               true,
		`{"media":{"track":[{"Format":"AVC"}]}}`: true,
		`{"media":{"track":[{"@type":"General"}]}}`:  false,
		`{"media":{"track":[{"@type":"Newfound"}]}}`: false,
		`{"media":{"track":[{},{"@type":"Video"}]}}`: false,
	} {
		got, err := ParseJSON([]byte(doc))
		if err != nil {
			t.Errorf("ParseJSON(%s): %v", doc, err)
		}
		if got.NoTracks != want {
			t.Errorf("ParseJSON(%s).NoTracks = %t, want %t", doc, got.NoTracks, want)
		}
	}
}

type emptyInspector struct{}

func (emptyInspector) Inspect(context.Context, string) (media.Info, error) {
	return media.Info{}, nil
}

func TestBuildNamesUnreadableCompanion(t *testing.T) {
	video := filepath.Join(t.TempDir(), "a.mkv")
	if err := os.WriteFile(video, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	missing := video + ".ass"
	_, statErr := os.Stat(missing)

	_, err := NewBuilder(emptyInspector{}).Build(t.Context(), Input{
		MediaPath:      video,
		RecordPath:     "inbox:a.mkv",
		CompanionPaths: []CompanionInput{{MediaPath: missing, RecordPath: "inbox:a.ass"}},
	})
	companion, ok := errors.AsType[*CompanionError](err)
	if !ok || companion.RecordPath != "inbox:a.ass" {
		t.Fatalf("err = %#v, want CompanionError for inbox:a.ass", err)
	}
	// Scan reports this error as it is.
	if err.Error() != statErr.Error() || !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %q, want the text and the cause of %q", err, statErr)
	}
}
