package mediainfo

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

const (
	// restrictedMode is the first argument that turns this executable into the
	// start of a restricted probe.
	restrictedMode = "restricted-probe"

	// restrictedExit is the exit status of a child that did not become the
	// command. Shells and dynamic loaders use 126 and 127.
	restrictedExit = 125

	// restrictedLocale is the whole environment of the command. Without a
	// locale a mediainfo built for glibc cannot open non-ASCII names.
	restrictedLocale = "LC_ALL=C.UTF-8"
)

// libraryDirs hold the dynamic loader and the libraries of mediainfo. glibc
// names its loader below /lib64. Everything below them can be listed, read and
// executed.
var libraryDirs = []string{"/lib", "/usr/lib", "/lib64"}

// RestrictionError signals that the child which starts mediainfo could not set
// its file and TCP limits, or could not start mediainfo under them.
type RestrictionError struct {
	Inner error
}

func (e *RestrictionError) Error() string { return e.Inner.Error() }

func (e *RestrictionError) Unwrap() error { return e.Inner }

// restrictedCommand returns the command line that runs command under limits.
func restrictedCommand(media, command string, args []string) (self string, selfArgs []string, err error) {
	resolved, err := exec.LookPath(command)
	if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
		return "", nil, &MissingBinaryError{Command: command, Inner: err}
	}
	if err != nil {
		return "", nil, fmt.Errorf("mediainfo: %w", err)
	}
	// Without this check a file that is gone would look like missing limits.
	if _, err := os.Stat(media); err != nil {
		return "", nil, fmt.Errorf("mediainfo: inspect: %w", err)
	}
	if self, err = os.Executable(); err != nil {
		return "", nil, &RestrictionError{Inner: fmt.Errorf("mediainfo: %w", err)}
	}
	return self, append([]string{restrictedMode, media, resolved}, args...), nil
}

// RunRestricted is the private mode of the executable that starts a restricted
// probe. Without its arguments it does nothing. With them it sets limits on
// this process and becomes the command, and never returns. It holds the
// environment of the server until then; the command gets restrictedLocale only.
// The command can open one media file, itself and what is below libraryDirs, all
// without writing, and cannot connect or bind a TCP socket. docs/deployment.md
// names what the limits do not cover.
func RunRestricted(args []string) {
	if len(args) < 3 || args[0] != restrictedMode {
		return
	}
	media, command := args[1], args[2]
	err := landlock.V4.Restrict(
		landlock.RODirs(libraryDirs...).IgnoreIfMissing(),
		landlock.ROFiles(command),
		landlock.PathAccess(ll.AccessFSReadFile, media),
	)
	if err != nil {
		exitRestricted("cannot set the file and TCP limits; they need Linux 6.7 or later with Landlock", err)
	}
	err = syscall.Exec(command, args[2:], []string{restrictedLocale})
	exitRestricted("cannot start the command under the file and TCP limits", err)
}

func exitRestricted(message string, err error) {
	fmt.Fprintf(os.Stderr, "kura: %s: %v\n", message, err)
	os.Exit(restrictedExit)
}
