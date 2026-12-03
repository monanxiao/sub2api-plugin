package recovery

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"iqguard/internal/authrecovery/config"
)

func TestWarehouseUsageOnlyReadsPlatformRecordedData(t *testing.T) {
	for _, tc := range []struct {
		name, extra, sampledAt string
		fiveHour, sevenDay     *float64
	}{
		{"recorded-zero-and-percentage", `{"codex_5h_used_percent":0,"codex_7d_used_percent":42.5,"codex_usage_updated_at":"2026-11-01T03:04:05Z","secret":"fixture-platform-secret"}`, "2026-11-01T03:04:05Z", usagePercent(0), usagePercent(42.5)},
		{"single-window-without-sample-time", `{"codex_7d_used_percent":105}`, "", nil, usagePercent(105)},
		{"string-numbers", `{"codex_5h_used_percent":"12.5","codex_7d_used_percent":"0"}`, "", usagePercent(12.5), usagePercent(0)},
		{"expired-window", `{"codex_5h_used_percent":63,"codex_5h_reset_at":"2020-01-01T00:00:00Z"}`, "", usagePercent(0), nil},
		{"relative-reset", `{"codex_5h_used_percent":63,"codex_5h_reset_after_seconds":18000,"codex_usage_updated_at":"2020-01-01T00:00:00Z"}`, "2020-01-01T00:00:00Z", usagePercent(0), nil},
		{"missing", `{}`, "", nil, nil},
		{"null-and-invalid", `{"codex_5h_used_percent":null,"codex_7d_used_percent":"unknown"}`, "", nil, nil},
		{"negative-and-nonfinite", `{"codex_5h_used_percent":-1,"codex_7d_used_percent":"NaN"}`, "", nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var requests atomic.Int32
			// Saved usage does not require an upstream account ID or a usable token.
			row := `{"id":7,"platform":"openai","type":"oauth","status":"error","credentials":{"email":"one@example.test","plan_type":"free","access_token":"fixture-token"},"extra":` + tc.extra + `}`
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests.Add(1)
				if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != "fixture-key" {
					t.Errorf("usage must only read the platform directory: %s %s", r.Method, r.URL.Path)
					w.WriteHeader(http.StatusNotFound)
					return
				}
				fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":1,"total":1,"items":[`+row+`]}}`)
			}))
			defer srv.Close()
			c := config.Default()
			c.AdminBaseURL, c.AdminAPIKey = srv.URL, "fixture-key"
			result, err := ReadWarehouseAccount(context.Background(), c, "one@example.test", "usage")
			if requests.Load() != 1 {
				t.Fatalf("unexpected number of requests: %d", requests.Load())
			}
			if tc.fiveHour == nil && tc.sevenDay == nil {
				if err == nil || err.Error() != "平台尚未记录该账号用量" || result.Usage != nil {
					t.Fatalf("missing platform usage must stay unknown: %+v %v", result, err)
				}
				return
			}
			if err != nil || result.Profile == nil || result.Usage == nil {
				t.Fatalf("cannot read stored platform usage: %+v %v", result, err)
			}
			profile, usage := result.Profile, result.Usage
			if profile.ID != 7 || profile.Email != "one@example.test" || profile.StatusSource != "host_usage" ||
				profile.PlanType != "" || profile.SubscriptionExpiresAt != "" || profile.AccountStatus != "" ||
				usage.StatusSource != "host_usage" || usage.CheckedAt != tc.sampledAt {
				t.Fatalf("platform usage polluted account facts or changed the sample time: %+v", result)
			}
			if _, err := time.Parse(time.RFC3339Nano, profile.CheckedAt); err != nil {
				t.Fatalf("missing directory read time: %+v", profile)
			}
			for _, pair := range []struct {
				window *UsageWindow
				want   *float64
			}{{usage.FiveHour, tc.fiveHour}, {usage.SevenDay, tc.sevenDay}} {
				if (pair.window == nil) != (pair.want == nil) || pair.want != nil && (pair.window.Utilization == nil || *pair.window.Utilization != *pair.want) {
					t.Fatalf("stored platform window changed: got=%+v want=%v", pair.window, pair.want)
				}
			}
			raw, err := json.Marshal(result)
			if err != nil || strings.Contains(string(raw), "fixture-platform-secret") || strings.Contains(string(raw), "fixture-token") {
				t.Fatal("platform usage must only publish sanitized fields")
			}
		})
	}
}

func usagePercent(value float64) *float64 { return &value }
