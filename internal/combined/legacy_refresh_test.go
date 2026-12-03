package combined

import (
	"context"
	"encoding/json"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestLegacyDirectoryRefreshFieldsDoNotBlockConfiguration(t *testing.T) {
	ctx := context.Background()
	p := New()
	defer p.Close()
	raw := []byte(`{"disable_on_failure":false,"refresh_request_id":"saved-refresh-request","refresh_runtime_id":"previous-runtime","auto_login":{"interval_seconds":45}}`)
	for attempt := 1; attempt <= 2; attempt++ {
		response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: raw})
		if err != nil || !response.GetApplied() {
			t.Fatalf("loading the same legacy configuration #%d failed: %s %v", attempt, response.GetMessage(), err)
		}
	}
	validated, err := p.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: raw})
	if err != nil || !validated.GetValid() {
		t.Fatalf("legacy config validation failed: %v %v", validated, err)
	}
	var normalized map[string]json.RawMessage
	if err := json.Unmarshal(validated.GetNormalizedConfigJson(), &normalized); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"refresh_request_id", "refresh_runtime_id"} {
		if _, exists := normalized[name]; exists {
			t.Fatalf("retired command %s remained in persisted configuration", name)
		}
	}
	changed := []byte(`{"disable_on_failure":false,"interval_minutes":47,"refresh_request_id":"saved-refresh-request","refresh_runtime_id":"previous-runtime","auto_login":{"interval_seconds":90}}`)
	response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: changed})
	if err != nil || !response.GetApplied() {
		t.Fatalf("ordinary settings save was blocked by retired refresh fields: %s %v", response.GetMessage(), err)
	}
	var iqSettings struct {
		Interval int `json:"interval_minutes"`
	}
	var loginSettings struct {
		Interval int `json:"interval_seconds"`
	}
	if json.Unmarshal(p.iqSettings, &iqSettings) != nil || json.Unmarshal(p.loginSettings, &loginSettings) != nil || iqSettings.Interval != 47 || loginSettings.Interval != 90 {
		t.Fatal("legacy refresh prevented ordinary settings from reaching both modules")
	}
	health, err := p.Health(ctx, &pluginv1.HealthRequest{})
	if err != nil {
		t.Fatal(err)
	}
	var status struct {
		RefreshID     string `json:"directory_refresh_request_id"`
		RefreshStatus string `json:"directory_refresh_status"`
		Running       bool   `json:"running"`
	}
	if err := json.Unmarshal([]byte(health.GetStatusJson()), &status); err != nil {
		t.Fatal(err)
	}
	if status.RefreshID != "" || status.RefreshStatus != "" || status.Running {
		t.Fatalf("loading settings replayed the retired refresh command: %+v", status)
	}
}
