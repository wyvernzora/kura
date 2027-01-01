//go:build unix

package fsop

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/mediainfo"
)

// copyAcross runs the cross-device branch of SafeMoveFile, which a single
// file system never reaches.
func copyAcross(from, to string) error {
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	return copyThenRemove(from, to, info)
}

func wantNames(t *testing.T, dir string, want ...string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, entry := range entries {
		got = append(got, entry.Name())
	}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("%s holds %q, want %q", filepath.Base(dir), got, want)
	}
}

// startCopy copies from a pipe and returns in the middle of the copy, with what
// a killed process would leave behind. finish ends the source and the copy.
func startCopy(t *testing.T, from, to string, body []byte) (finish func() error) {
	t.Helper()
	if err := syscall.Mkfifo(from, 0o600); err != nil {
		t.Skipf("no named pipes: %v", err)
	}
	done := make(chan error, 1)
	go func() { done <- copyAcross(from, to) }()
	pipe, err := os.OpenFile(from, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	// More than a pipe holds: the write returns once the copy has taken some.
	if _, err := pipe.Write(body); err != nil {
		t.Fatal(err)
	}
	return func() error {
		_ = pipe.Close()
		return <-done
	}
}

// onlyUnfinished returns the one file in dir, which must be an unfinished copy
// that scan does not take for a video.
func onlyUnfinished(t *testing.T, dir string) string {
	t.Helper()
	found, err := filepath.Glob(filepath.Join(dir, ".kura-copy-*.partial"))
	if err != nil || len(found) != 1 || mediainfo.RecognizedVideoFile(found[0]) {
		t.Fatalf("unfinished copies = %q, %v, want one that is not a video", found, err)
	}
	wantNames(t, dir, filepath.Base(found[0]))
	return found[0]
}

func TestCopyThenRemove_TargetAppearsOnlyWhenComplete(t *testing.T) {
	inbox, season := t.TempDir(), t.TempDir()
	to := filepath.Join(season, "to.mkv")
	finish := startCopy(t, filepath.Join(inbox, "from.mkv"), to, make([]byte, 1<<20))
	onlyUnfinished(t, season)

	if err := os.WriteFile(to, []byte("another file"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := finish(); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("err = %v, want the target to be refused", err)
	}
	if body, err := os.ReadFile(to); err != nil || string(body) != "another file" {
		t.Fatalf("target = %q, %v, want it untouched", body, err)
	}
	wantNames(t, season, "to.mkv")
	wantNames(t, inbox, "from.mkv")
}

func TestCopyThenRemove_FailedRenameKeepsTheSource(t *testing.T) {
	inbox, season := t.TempDir(), t.TempDir()
	finish := startCopy(t, filepath.Join(inbox, "from.mkv"), filepath.Join(season, "to.mkv"), make([]byte, 1<<20))
	if err := os.Remove(onlyUnfinished(t, season)); err != nil {
		t.Fatal(err)
	}
	if err := finish(); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("err = %v, want the rename error", err)
	}
	wantNames(t, season)
	wantNames(t, inbox, "from.mkv")
}

func TestCopyThenRemove_OverlappingCopiesIntoOneDirectory(t *testing.T) {
	inbox, season := t.TempDir(), t.TempDir()
	names := []string{"a.mkv", "b.mkv"}
	var finish []func() error
	for _, name := range names {
		body := bytes.Repeat([]byte(name), 1<<18)
		finish = append(finish, startCopy(t, filepath.Join(inbox, name), filepath.Join(season, name), body))
	}
	for i, name := range names {
		if err := finish[i](); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
	for _, name := range names {
		got, err := os.ReadFile(filepath.Join(season, name))
		if err != nil || !bytes.Equal(got, bytes.Repeat([]byte(name), 1<<18)) {
			t.Errorf("%s holds %d bytes starting %.5q, %v, want its own", name, len(got), got, err)
		}
	}
	wantNames(t, season, names...)
	wantNames(t, inbox)
}

func TestCopyThenRemove_ErrorLeavesOnlyTheSource(t *testing.T) {
	// Reading a directory fails after the target file has been created.
	inbox, season := t.TempDir(), t.TempDir()
	from := filepath.Join(inbox, "from.mkv")
	if err := os.Mkdir(from, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := copyAcross(from, filepath.Join(season, "to.mkv")); !errors.Is(err, syscall.EISDIR) {
		t.Fatalf("err = %v, want the read error", err)
	}
	wantNames(t, season)
	wantNames(t, inbox, "from.mkv")
}

func TestCopyThenRemove_LeavesOlderLeftoverAlone(t *testing.T) {
	restore := SetPermissionMask(0o027)
	t.Cleanup(restore)
	inbox, season := t.TempDir(), t.TempDir()
	from, to := filepath.Join(inbox, "from.mkv"), filepath.Join(season, strings.Repeat("長", 83)+".mkv")
	body := bytes.Repeat([]byte("body"), 1000)
	if err := os.WriteFile(from, body, 0o644); err != nil {
		t.Fatal(err)
	}
	mtime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	if err := os.Chtimes(from, mtime, mtime); err != nil {
		t.Fatal(err)
	}
	leftover := filepath.Join(season, ".kura-copy-OLD.partial")
	if err := os.WriteFile(leftover, []byte("cut off"), 0o400); err != nil {
		t.Fatal(err)
	}
	if err := copyAcross(from, to); err != nil {
		t.Fatal(err)
	}
	wantNames(t, season, filepath.Base(leftover), filepath.Base(to))
	if old, err := os.ReadFile(leftover); err != nil || string(old) != "cut off" {
		t.Fatalf("leftover = %q, %v, want it untouched", old, err)
	}
	wantNames(t, inbox)
	got, err := os.ReadFile(to)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("target has %d bytes, %v, want the %d of the source", len(got), err, len(body))
	}
	info, err := os.Stat(to)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != fs.FileMode(0o640) || !info.ModTime().Equal(mtime) {
		t.Fatalf("mode %v, mtime %v, want -rw-r----- and %v", info.Mode(), info.ModTime(), mtime)
	}
}
