package combined

import (
	"context"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestLegacyRefreshFieldsDoNotBypassLoginCommandChecks(t *testing.T) {
	p := New()
	defer p.Close()
	ctx := context.Background()
	initial, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"disable_on_failure":false}`)})
	if err != nil || !initial.GetApplied() {
		t.Fatalf("initial config failed: %v %v", initial, err)
	}
	settingsOnly := []byte(`{"disable_on_failure":false,"refresh_request_id":"refresh-fixture","refresh_runtime_id":"runtime-fixture","auto_login":{"interval_seconds":90}}`)
	if response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: settingsOnly}); err != nil || !response.GetApplied() {
		t.Fatalf("obsolete refresh fields blocked normal settings: %v %v", response, err)
	}
	raw := []byte(`{"disable_on_failure":false,"refresh_request_id":"refresh-fixture","refresh_runtime_id":"runtime-fixture","auto_login":{"action_request_id":"login-refresh-fixture","action_runtime_id":"runtime-fixture","action_type":"refresh"}}`)
	response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: raw})
	if err != nil || response.GetApplied() || !strings.Contains(response.GetMessage(), "运行实例") {
		t.Fatalf("retired refresh fields bypassed live login command validation: %v %v", response, err)
	}
}
