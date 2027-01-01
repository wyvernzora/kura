// Package fsop provides small filesystem primitives that don't fit any
// specific storage artifact: cross-device file moves, atomic renames, etc.
//
// Kept narrow on purpose. Anything growing beyond a few helpers should
// move to its own package.
package fsop

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"syscall"
)

// SafeMoveFile moves from to to and refuses to overwrite an existing target
// under Kura's single-writer library model.
// It uses an O(1) rename for normal same-filesystem moves and only copies
// file contents for true cross-device moves. Destination permission
// normalization is best-effort: Kura tries to mirror owner read/write bits to
// the group, align the file group with its parent, and reduce permissions by
// the configured permission mask, but a successful move is not rolled back if
// an NFS export or container UID/GID policy rejects chmod/chown.
//
// Returns an error if to already exists — callers must not rely on silent
// overwrite semantics.
func SafeMoveFile(from, to string) error {
	if from == to {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(to), 0o775); err != nil {
		return err
	}
	if err := refuseExisting(to); err != nil {
		return err
	}
	info, err := os.Lstat(from)
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("fsop: cannot move non-regular file %q", from)
	}
	if err := os.Rename(from, to); err != nil {
		if isCrossDeviceMove(err) {
			return copyThenRemove(from, to, info)
		}
		return err
	}
	_ = normalizeMovedFile(to, info)
	bestEffortSyncParent(to)
	bestEffortSyncParent(from)
	return nil
}

func refuseExisting(to string) error {
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("fsop: target %q already exists", to)
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// copyThenRemove gives the file its final name only when the copy is complete,
// so a killed process never leaves a cut-off file under that name. Until then
// the name is random: a call removes only the temporary file it created itself.
func copyThenRemove(from, to string, info os.FileInfo) error {
	src, err := os.Open(from)
	if err != nil {
		return err
	}
	defer src.Close()
	openedInfo, err := src.Stat()
	if err != nil {
		return err
	}
	if !os.SameFile(info, openedInfo) {
		return fmt.Errorf("fsop: source changed while moving %q", from)
	}
	tmp := filepath.Join(filepath.Dir(to), ".kura-copy-"+rand.Text()+".partial")
	dst, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, info.Mode())
	if err != nil {
		return err
	}
	// After the rename there is nothing left to remove.
	defer func() { _ = os.Remove(tmp) }()
	defer dst.Close()
	if _, err := io.Copy(dst, src); err != nil {
		return err
	}
	if err := dst.Sync(); err != nil {
		return err
	}
	dstInfo, err := dst.Stat()
	if err != nil {
		return err
	}
	if err := dst.Close(); err != nil {
		return err
	}
	// mtime preservation is a scan convenience, not a safety property.
	_ = os.Chtimes(tmp, info.ModTime(), info.ModTime())
	_ = normalizeMovedFile(tmp, dstInfo)
	// The copy can take minutes, and a rename would overwrite.
	if err := refuseExisting(to); err != nil {
		return err
	}
	if err := os.Rename(tmp, to); err != nil {
		return err
	}
	bestEffortSyncParent(to)
	if err := os.Remove(from); err != nil {
		return err
	}
	bestEffortSyncParent(from)
	return nil
}

func bestEffortSyncParent(path string) {
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return
	}
	_ = dir.Sync()
	_ = dir.Close()
}

func isCrossDeviceMove(err error) bool {
	linkErr, ok := errors.AsType[*os.LinkError](err)
	if !ok {
		return false
	}
	return errors.Is(linkErr.Err, syscall.EXDEV)
}
