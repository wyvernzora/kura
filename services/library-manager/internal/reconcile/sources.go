package reconcile

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/wyvernzora/kura/services/library-manager/internal/domain/selector"
)

// checkSources verifies, before apply changes anything, that every file to move
// is there, that no earlier step moves it or writes to its path, and that
// staged trash is still the file that was staged. Each source costs one lstat.
func (e *executor) checkSources() error {
	used, listed := map[string]bool{}, map[string]bool{}
	missing := &SourceMissingError{}
	for _, step := range e.in.Plan.Steps {
		if step.Kind != StepFileMove {
			continue
		}
		from, to := e.absolutize(step.From), e.absolutize(step.To)
		info, err := os.Lstat(from)
		switch {
		case used[from] || errors.Is(err, fs.ErrNotExist) || err == nil && e.notAsStaged(step, from, info):
			if !listed[from] {
				listed[from] = true
				missing.add(e.displaySource(step.From))
			}
		case err != nil:
			// Unwrap drops the absolute path from the message.
			return fmt.Errorf("reconcile: nothing was changed: cannot check %s: %w", e.displaySource(step.From), errors.Unwrap(err))
		case !info.Mode().IsRegular() && (from != to || step.Owner.EpisodeIntent == "replace" || info.Mode().Type() != fs.ModeSymlink):
			// Only an in-place override may keep a recorded link. A replacement
			// must not: the link can point to the file that goes to trash.
			return fmt.Errorf("reconcile: nothing was changed: %s is not a regular file", e.displaySource(step.From))
		}
		used[from], used[to] = true, true
	}
	if missing.Total > 0 {
		return missing
	}
	return nil
}

// notAsStaged reports whether the file at from, a source of staged trash,
// differs from the one that was staged: a new file can have taken its path.
// A file without a recorded time is accepted. One that the record does not name
// is refused: the library can have moved since the plan was saved.
func (e *executor) notAsStaged(step Step, from string, info fs.FileInfo) bool {
	rec := step.Owner.Record
	if step.Owner.Kind != OwnerTrash || !step.Owner.OriginalEpisode.IsZero() || rec == nil {
		return false
	}
	media := ReplacedCompanion{Path: rec.Path, Size: rec.Size, MTime: rec.MTime}
	for _, f := range append([]ReplacedCompanion{media}, rec.Companions...) {
		if e.absolutize(f.Path) == from {
			return !f.MTime.IsZero() && (info.Size() != f.Size || info.ModTime().Unix() != f.MTime.Unix())
		}
	}
	return true
}

// displaySource returns a step source in selector form. Only the files of an
// extras directory carry an absolute path in the plan; they come from the
// inbox. Outside the inbox root, which can have changed since, only the file
// name is left.
func (e *executor) displaySource(from string) string {
	if !filepath.IsAbs(from) {
		return from
	}
	rel, err := filepath.Rel(e.deps.InboxRoot, from)
	if err != nil || !filepath.IsLocal(rel) {
		return filepath.Base(from)
	}
	return string(selector.Inbox) + ":" + filepath.ToSlash(rel)
}
