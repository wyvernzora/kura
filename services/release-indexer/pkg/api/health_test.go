package api_test

import (
	"encoding/json"
	"testing"

	"github.com/wyvernzora/kura/services/release-indexer/pkg/api"
)

// The gateway reads this body, and no OpenAPI contract describes it.
func TestHealthWireForm(t *testing.T) {
	got, err := json.Marshal(api.Health{Ok: true, Version: "0.6.1"})
	if want := `{"ok":true,"version":"0.6.1"}`; err != nil || string(got) != want {
		t.Errorf("health = %s, %v, want %s", got, err, want)
	}
}
