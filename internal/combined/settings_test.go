package combined

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestSharedConnectionNormalizationDropsObsoleteRunnerSelectors(t *testing.T) {
	raw := []byte(`{
		"enabled":true,"model":"fixture-model",
		"connection":{"admin_base_url":" https://fixture.example.test/ ","admin_api_key":" fixture-shared-key ","runner_hostname":{"obsolete":true}},
		"admin_base_url":"https://stale-iq.example.test","admin_api_key":"fixture-stale-iq-key","runner_hostname":"stale-iq-host",
		"auto_login":` + strings.TrimSuffix(loginFixture, "}") + `,"runner_hostname":"stale-login-host"}
	}`)
	p := New()
	t.Cleanup(p.Close)
	normalized, err := p.ValidateConfig(context.Background(), &pluginv1.ValidateConfigRequest{ConfigJson: raw})
	if err != nil || !normalized.GetValid() {
		t.Fatalf("shared configuration was rejected (%s, %v)", normalized.GetMessage(), err)
	}
	want := connectionSettings{AdminBaseURL: "https://fixture.example.test", AdminAPIKey: "fixture-shared-key"}
	assertConnection(t, normalized.GetNormalizedConfigJson(), want)

	var stored configFields
	if err := json.Unmarshal(normalized.GetNormalizedConfigJson(), &stored); err != nil {
		t.Fatal(err)
	}
	var login configFields
	if err := json.Unmarshal(stored["auto_login"], &login); err != nil {
		t.Fatal(err)
	}
	for _, name := range append(connectionFields[:], legacyRunnerHostname) {
		if _, found := stored[name]; found {
			t.Errorf("duplicate %s stored with IQ settings", name)
		}
		if _, found := login[name]; found {
			t.Errorf("duplicate %s stored with automatic login settings", name)
		}
	}
	var connection configFields
	if err := json.Unmarshal(stored["connection"], &connection); err != nil || len(connection) != len(connectionFields) {
		t.Fatal("normalized settings did not store one complete shared connection")
	}
	if _, found := connection[legacyRunnerHostname]; found {
		t.Fatal("normalized settings retained the obsolete shared runner selector")
	}
	settings, err := parseSettings(normalized.GetNormalizedConfigJson())
	if err != nil || !settings.Enabled || !settings.AutoLogin.Enabled || settings.Model != "fixture-model" || settings.AutoLogin.IntervalSeconds != 45 || len(settings.AutoLogin.LoginAccounts) != 1 {
		t.Fatal("normalizing the shared connection changed module settings")
	}
}

func TestMigrateLegacyConnections(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
		want connectionSettings
	}{
		{
			name: "IQ only",
			raw:  `{"admin_base_url":"https://iq.example.test/","admin_api_key":"fixture-iq-key","runner_hostname":"iq-host"}`,
			want: connectionSettings{"https://iq.example.test", "fixture-iq-key"},
		},
		{
			name: "login only",
			raw:  `{"admin_base_url":"http://127.0.0.1:8080","auto_login":{"admin_base_url":"https://login.example.test","admin_api_key":"fixture-login-key","runner_hostname":"login-host"}}`,
			want: connectionSettings{"https://login.example.test", "fixture-login-key"},
		},
		{
			name: "same origin prefers the login connection",
			raw:  `{"admin_base_url":"https://SHARED.example.test:443/","admin_api_key":"fixture-iq-key","runner_hostname":"iq-host","auto_login":{"admin_base_url":"https://shared.example.test","admin_api_key":"fixture-login-key","runner_hostname":"login-host"}}`,
			want: connectionSettings{"https://shared.example.test", "fixture-login-key"},
		},
		{
			name: "only IQ key keeps IQ connection",
			raw:  `{"admin_base_url":"https://iq.example.test","admin_api_key":"fixture-iq-key","runner_hostname":"iq-host","auto_login":{"admin_base_url":"https://other.example.test","runner_hostname":"login-host"}}`,
			want: connectionSettings{"https://iq.example.test", "fixture-iq-key"},
		},
		{
			name: "implicit legacy address does not create a conflict",
			raw:  `{"admin_api_key":"fixture-iq-key","auto_login":{"admin_base_url":"https://login.example.test","admin_api_key":"fixture-login-key"}}`,
			want: connectionSettings{"https://login.example.test", "fixture-login-key"},
		},
		{
			name: "missing chosen address uses the default without borrowing another host",
			raw:  `{"admin_base_url":"https://other.example.test","auto_login":{"admin_api_key":"fixture-login-key"}}`,
			want: connectionSettings{"http://127.0.0.1:8080", "fixture-login-key"},
		},
		{
			name: "connection explicitly clears the key",
			raw:  `{"admin_api_key":"fixture-iq-key","runner_hostname":"iq-host","auto_login":{"admin_api_key":"fixture-login-key","runner_hostname":"login-host"},"connection":{"admin_base_url":"https://shared.example.test","admin_api_key":"","runner_hostname":""}}`,
			want: connectionSettings{"https://shared.example.test", ""},
		},
	} {
		t.Run(test.name, func(t *testing.T) { assertConnection(t, []byte(test.raw), test.want) })
	}
}

func TestConflictingLegacyConnectionsNeedExplicitSharedSettings(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	ctx := context.Background()
	legacy := `{"admin_base_url":"https://iq.example.test:9443","admin_api_key":"fixture-iq-key","auto_login":{"admin_base_url":"https://iq.example.test","admin_api_key":"fixture-login-key"}}`
	validation, err := p.ValidateConfig(ctx, &pluginv1.ValidateConfigRequest{ConfigJson: []byte(legacy)})
	if err != nil || validation.GetValid() || !strings.Contains(validation.GetMessage(), "顶部「配置」") {
		t.Fatalf("conflicting legacy target was not identified (%s, %v)", validation.GetMessage(), err)
	}
	for _, secret := range []string{"fixture-iq-key", "fixture-login-key"} {
		if strings.Contains(validation.GetMessage(), secret) {
			t.Fatal("migration error disclosed credential")
		}
	}
	applied, err := p.ApplyConfig(ctx, &pluginv1.ApplyConfigRequest{ConfigJson: []byte(legacy)})
	if err != nil || applied.GetApplied() {
		t.Fatal("applied ambiguous legacy credentials")
	}
	confirmed := legacy[:len(legacy)-1] + `,"connection":{"admin_base_url":"https://confirmed.example.test","admin_api_key":"fixture-confirmed-key"}}`
	assertConnection(t, []byte(confirmed), connectionSettings{"https://confirmed.example.test", "fixture-confirmed-key"})
}

func TestSharedConnectionRejectsInvalidValues(t *testing.T) {
	for _, raw := range []string{
		`null`,
		`{"connection":null}`,
		`{"connection":[]}`,
		`{"connection":{"admin_api_key":42}}`,
		`{"connection":{"admin_api_key":null}}`,
		`{"connection":{"unrecognized":true}}`,
		`{"connection":{"admin_base_url":"https://fixture.example.test/api/v1"}}`,
		`{"connection":{"admin_base_url":"http://fixture.example.test"}}`,
		`{"connection":{"admin_api_key":"fixture\r\nkey"}}`,
	} {
		if _, err := parseSettings([]byte(raw)); err == nil {
			t.Errorf("accepted invalid shared connection fixture %s", raw)
		}
	}
}

func assertConnection(t *testing.T, raw []byte, want connectionSettings) {
	t.Helper()
	s, err := parseSettings(raw)
	if err != nil {
		t.Fatalf("parse failed: %v", err)
	}
	if s.Connection != want {
		t.Fatal("stored shared connection does not match expected settings")
	}
	if s.AdminBaseURL != want.AdminBaseURL || s.AutoLogin.AdminBaseURL != want.AdminBaseURL ||
		s.AdminAPIKey != want.AdminAPIKey || s.AutoLogin.AdminAPIKey != want.AdminAPIKey {
		t.Fatal("runtime modules did not receive the same shared settings")
	}
}
