package main

import (
	"runtime"
	"testing"

	"github.com/wyvernzora/kura/services/library-manager/internal/config"
	"github.com/wyvernzora/kura/services/library-manager/internal/coord"
	"github.com/wyvernzora/kura/services/library-manager/internal/mediainfo"
)

func TestServerRestrictsMediainfoOnLinux(t *testing.T) {
	cfg := config.Config{}
	cfg.Library.Root = t.TempDir()
	cfg.Metadata.MediaInfoCommand = "/opt/mediainfo"
	deps, err := buildDepsAsyncIndex(t.Context(), func(string) string { return "" }, cfg, coord.NewCLICoordinator(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := deps.Index.WaitReady(t.Context()); err != nil {
		t.Fatal(err)
	}
	inspector, ok := deps.Inspector.(mediainfo.Inspector)
	if !ok || inspector.Command != "/opt/mediainfo" || inspector.Restrict != (runtime.GOOS == "linux") {
		t.Errorf("inspector = %+v, want /opt/mediainfo, restricted on Linux only", deps.Inspector)
	}
}
