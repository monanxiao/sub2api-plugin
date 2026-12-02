package combined

import (
	"context"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestIQRefreshCannotChangeLoginSettingsOrCombineCommands(t *testing.T) {
	p := New()
	defer p.Close()
	ctx := context.Background()
	initial, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(`{"disable_on_failure":false}`)})
	if err != nil || !initial.GetApplied() {
		t.Fatalf("initial config failed: %v %v", initial, err)
	}
	for _, raw := range []string{
		`{"disable_on_failure":false,"refresh_request_id":"refresh-fixture","refresh_runtime_id":"runtime-fixture","auto_login":{"interval_seconds":90}}`,
		`{"disable_on_failure":false,"refresh_request_id":"refresh-fixture","refresh_runtime_id":"runtime-fixture","auto_login":{"action_request_id":"login-refresh-fixture","action_runtime_id":"runtime-fixture","action_type":"refresh"}}`,
	} {
		response, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(raw)})
		if err != nil || response.GetApplied() || !strings.Contains(response.GetMessage(), "单独提交") {
			t.Fatalf("IQ refresh changed another module or combined commands: %v %v", response, err)
		}
	}
}
