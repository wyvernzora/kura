package rest

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/jobs"
	"github.com/wyvernzora/kura/services/library-manager/internal/storage/indexfile"
	"github.com/wyvernzora/kura/services/library-manager/internal/workflow"
)

func newInboxTestServer(t *testing.T) (server *Server, inboxRoot string) {
	t.Helper()
	libRoot := t.TempDir()
	inboxRoot = t.TempDir()
	idx := indexfile.New(libRoot, indexfile.Config{BuildOptions: indexfile.DefaultBuildOptions()})
	registry := jobs.NewRegistry(context.Background(), jobs.Config{
		JobTimeout:     time.Hour,
		Retention:      time.Hour,
		ReaperInterval: time.Hour,
		LibRoot:        libRoot,
	}, nil)
	t.Cleanup(func() { registry.Shutdown(time.Second) })
	deps := workflow.Deps{
		LibRoot:     libRoot,
		InboxRoot:   inboxRoot,
		Index:       idx,
		Coordinator: coord.NewCLICoordinator(),
		Now:         time.Now,
		Jobs:        registry,
	}
	return NewServer(Deps{Workflow: deps}), inboxRoot
}

func writeInboxFile(t *testing.T, root, rel string) {
	t.Helper()
	full := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
}
