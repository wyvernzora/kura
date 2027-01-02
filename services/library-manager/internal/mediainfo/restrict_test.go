//go:build unix

package mediainfo

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
	"golang.org/x/sys/unix"
)

// fakeStarted is the first thing that fakeMediainfo prints to stderr. The error
// of Inspect holds it if fakeMediainfo ran and failed.
const fakeStarted = "fake mediainfo started"

// The test binary stands in for the service, which starts itself, and for
// mediainfo.
func TestMain(m *testing.M) {
	RunRestricted(os.Args[1:])
	if len(os.Args) == 4 && os.Args[1] == "--Output=JSON" {
		fakeMediainfo(os.Args[3])
	}
	os.Exit(m.Run())
}

// fakeMediainfo does what the media file says, "<operation> <target>", and
// reports the outcome as the title. It ends with syscall.Exit, because os.Exit
// waits for a second under the race detector.
func fakeMediainfo(path string) {
	fmt.Fprintln(os.Stderr, fakeStarted)
	order, err := os.ReadFile(path)
	if err != nil {
		panic(err)
	}
	operation, target, _ := strings.Cut(string(order), " ")
	switch operation {
	case "read":
		_, err = os.ReadFile(target)
	case "write":
		err = os.WriteFile(target, []byte("written"), 0o600)
	case "connect":
		var conn net.Conn
		if conn, err = net.DialTimeout("tcp", target, 5*time.Second); err == nil {
			err = conn.Close()
		}
	case "bind":
		var listener net.Listener
		if listener, err = listenTCP(target); err == nil {
			err = listener.Close()
		}
	case "env":
		if _, set := os.LookupEnv(target); !set {
			err = errors.New("unset")
		}
	case "environment": // is exactly the target
		if !slices.Equal(os.Environ(), []string{target}) {
			err = errors.New("no")
		}
	case "fail":
		syscall.Exit(3)
	case "sleep":
		time.Sleep(time.Minute)
	}
	outcome := "ok"
	if errors.Is(err, syscall.EACCES) {
		outcome = "refused"
	} else if err != nil {
		outcome = err.Error()
	}
	title, _ := json.Marshal(outcome)
	fmt.Printf(`{"media":{"track":[{"@type":"General","Title":%s}]}}`, title)
	syscall.Exit(0)
}

// listenTCP avoids Multipath TCP, the default of net.Listen, which Landlock
// does not limit.
func listenTCP(address string) (net.Listener, error) {
	var config net.ListenConfig
	config.SetMultipathTCP(false)
	return config.Listen(context.Background(), "tcp", address)
}

func needLandlock(t *testing.T) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("the limits need Linux")
	}
	if version, err := ll.LandlockGetABIVersion(); err != nil || version < 4 {
		t.Skipf("the limits need Landlock ABI 4, this kernel has %d (%v)", version, err)
	}
}

// fakeInspector runs the test binary in place of mediainfo.
func fakeInspector(t *testing.T, restrict bool) Inspector {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	return Inspector{Command: self, Restrict: restrict}
}

func writeOrder(t *testing.T, path, order string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(order), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRestrictedProbeReadsOddNames(t *testing.T) {
	needLandlock(t)
	for _, name := range []string{
		"plain.mkv", "with space.mkv", "a:b,c=d.mkv", "-dash.mkv", "new\nline.mkv", "日本語 é.mkv", `quote"'$x.mkv`,
	} {
		path := filepath.Join(t.TempDir(), name)
		writeOrder(t, path, "read "+path)
		info, err := fakeInspector(t, true).Inspect(t.Context(), path)
		if err != nil || info.Title != "ok" {
			t.Errorf("Inspect(%q) = %+v, %v, want the file read", path, info, err)
		}
	}
}

// Each operation works for the same program without the limits, and for the
// server process after a restricted probe.
func TestRestrictedProbeRefusals(t *testing.T) {
	needLandlock(t)
	listener, err := listenTCP("127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	dir := t.TempDir()
	sibling := writeOrder(t, filepath.Join(dir, "sibling.mkv"), "an ordinary file")
	address := listener.Addr().String()
	media := filepath.Join(dir, "selected.mkv")

	for _, tt := range []struct{ name, order string }{
		{"read a file beside it", "read " + sibling},
		{"write a file beside it", "write " + filepath.Join(dir, "new")},
		{"write the selected file", "write " + media},
		{"TCP connect", "connect " + address},
		{"TCP bind", "bind 127.0.0.1:0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, run := range []struct {
				restrict bool
				want     string
			}{{true, "refused"}, {false, "ok"}} {
				writeOrder(t, media, tt.order)
				info, err := fakeInspector(t, run.restrict).Inspect(t.Context(), media)
				if err != nil || info.Title != run.want {
					t.Errorf("limits %t: %q = %q, %v, want %q", run.restrict, tt.order, info.Title, err, run.want)
				}
			}
		})
	}

	writeOrder(t, filepath.Join(dir, "after"), "the server still writes")
	conn, err := net.Dial("tcp", address)
	if err != nil {
		t.Fatalf("the server cannot connect after a restricted probe: %v", err)
	}
	conn.Close()
	writeOrder(t, sibling, "read "+sibling)
	if info, err := fakeInspector(t, true).Inspect(t.Context(), sibling); err != nil || info.Title != "ok" {
		t.Errorf("probe of another file = %+v, %v, want it read", info, err)
	}
}

func TestRestrictedProbeHasOnlyTheLocale(t *testing.T) {
	needLandlock(t)
	const name = "KURA_TEST_SYNTHETIC"
	t.Setenv(name, "synthetic")
	media := writeOrder(t, filepath.Join(t.TempDir(), "a.mkv"), "env "+name)
	for restrict, want := range map[bool]string{true: "unset", false: "ok"} {
		info, err := fakeInspector(t, restrict).Inspect(t.Context(), media)
		if err != nil || info.Title != want {
			t.Errorf("limits %t: %s is %q, %v, want %q", restrict, name, info.Title, err, want)
		}
	}
	if os.Getenv(name) != "synthetic" {
		t.Errorf("%s is gone in the server", name)
	}

	writeOrder(t, media, "environment LC_ALL=C.UTF-8")
	if info, err := fakeInspector(t, true).Inspect(t.Context(), media); err != nil || info.Title != "ok" {
		t.Errorf("only LC_ALL=C.UTF-8 under the limits: %q, %v, want ok", info.Title, err)
	}
}

func TestRestrictedProbeMissingMediainfo(t *testing.T) {
	media := writeOrder(t, filepath.Join(t.TempDir(), "a.mkv"), "")
	for _, command := range []string{"kura-no-such-mediainfo", filepath.Join(t.TempDir(), "mediainfo")} {
		_, err := Inspector{Command: command, Restrict: true}.Inspect(t.Context(), media)
		if missing, ok := errors.AsType[*MissingBinaryError](err); !ok || missing.Command != command {
			t.Errorf("Inspect with %q = %v, want MissingBinaryError", command, err)
		}
	}
}

// A file that only the parent can reach passes its check, and then the child
// cannot name it in the limits.
func TestRestrictedProbeFailsClosed(t *testing.T) {
	needLandlock(t)
	file, err := os.Open(writeOrder(t, filepath.Join(t.TempDir(), "a.mkv"), ""))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	// A high number, which the child does not use for a file of its own.
	fd, err := unix.FcntlInt(file.Fd(), unix.F_DUPFD_CLOEXEC, 200)
	if err != nil {
		t.Fatal(err)
	}
	defer unix.Close(fd)
	path := fmt.Sprintf("/dev/fd/%d", fd)

	_, err = fakeInspector(t, false).Inspect(t.Context(), path)
	if err == nil || !strings.Contains(err.Error(), fakeStarted) {
		t.Errorf("without limits: %v, want the command started", err)
	}
	_, err = fakeInspector(t, true).Inspect(t.Context(), path)
	if _, ok := errors.AsType[*RestrictionError](err); !ok {
		t.Fatalf("with limits: %v, want RestrictionError", err)
	}
	if strings.Contains(err.Error(), fakeStarted) {
		t.Errorf("with limits: %v, want the command not started", err)
	}
	for _, want := range []string{"exit status 125", "cannot set the file and TCP limits", "no such file or directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("with limits: %v, want %q in it", err, want)
		}
	}
}

func TestRestrictedProbeOfMissingFile(t *testing.T) {
	dir := t.TempDir()
	dangling := filepath.Join(dir, "dangling.mkv")
	if err := os.Symlink("gone.mkv", dangling); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{filepath.Join(dir, "missing.mkv"), dangling} {
		_, err := fakeInspector(t, true).Inspect(t.Context(), path)
		if _, ok := errors.AsType[*RestrictionError](err); ok || !errors.Is(err, fs.ErrNotExist) || !strings.Contains(err.Error(), path) {
			t.Errorf("err = %v, want that %s does not exist, and no RestrictionError", err, path)
		}
	}
}

func TestRestrictedProbeReportsFailureOfMediainfo(t *testing.T) {
	needLandlock(t)
	media := writeOrder(t, filepath.Join(t.TempDir(), "a.mkv"), "fail")
	_, err := fakeInspector(t, true).Inspect(t.Context(), media)
	if _, ok := errors.AsType[*RestrictionError](err); ok {
		t.Errorf("err = %#v, want no RestrictionError", err)
	}
	if err == nil || !strings.Contains(err.Error(), "exit status 3") || !strings.Contains(err.Error(), fakeStarted) {
		t.Errorf("err = %v, want exit status 3 of a started command", err)
	}
}

// A script needs its interpreter, which the limits do not allow.
func TestRestrictedProbeRefusesScript(t *testing.T) {
	needLandlock(t)
	dir := t.TempDir()
	script := filepath.Join(dir, "mediainfo")
	if err := os.WriteFile(script, []byte("#!/bin/sh\necho '{}'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	media := writeOrder(t, filepath.Join(dir, "a.mkv"), "")
	if _, err := (Inspector{Command: script}).Inspect(t.Context(), media); err != nil {
		t.Fatalf("script without limits: %v", err)
	}
	_, err := Inspector{Command: script, Restrict: true}.Inspect(t.Context(), media)
	if _, ok := errors.AsType[*RestrictionError](err); !ok || !strings.Contains(err.Error(), "cannot start the command") {
		t.Errorf("script with limits: %v, want RestrictionError", err)
	}
}

func TestRestrictedProbeIsKilled(t *testing.T) {
	needLandlock(t)
	for _, tt := range []struct {
		name    string
		timeout time.Duration
		want    error
	}{
		{"cancellation", time.Minute, context.Canceled},
		{"timeout", 2 * time.Second, context.DeadlineExceeded},
	} {
		t.Run(tt.name, func(t *testing.T) {
			media := writeOrder(t, filepath.Join(t.TempDir(), "a.mkv"), "sleep")
			inspector := fakeInspector(t, true)
			inspector.Timeout = tt.timeout
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			done := make(chan error, 1)
			go func() {
				_, err := inspector.Inspect(ctx, media)
				done <- err
			}()
			want := []string{inspector.Command, "--Output=JSON", "--", media}
			for deadline := time.Now().Add(10 * time.Second); !processRuns(t, want); time.Sleep(5 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("the restricted command never ran")
				}
			}
			if tt.want == context.Canceled {
				cancel()
			}
			select {
			case err := <-done:
				if !errors.Is(err, tt.want) {
					t.Errorf("err = %v, want %v", err, tt.want)
				}
			case <-time.After(20 * time.Second):
				t.Fatal("Inspect did not return")
			}
			if processRuns(t, want) {
				t.Error("the restricted command still runs")
			}
		})
	}
}

// processRuns reports whether a process has exactly this command line.
func processRuns(t *testing.T, args []string) bool {
	t.Helper()
	files, err := filepath.Glob("/proc/[0-9]*/cmdline")
	if err != nil || len(files) == 0 {
		t.Fatalf("no processes in /proc: %v", err)
	}
	for _, file := range files {
		raw, _ := os.ReadFile(file)
		if string(raw) == strings.Join(args, "\x00")+"\x00" {
			return true
		}
	}
	return false
}
