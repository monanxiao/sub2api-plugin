package guard

import (
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
)

func TestAccountEligibility(t *testing.T) {
	now := time.Date(2026, time.December, 1, 8, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		aggregate   bool
		metadata    string
		eligible    bool
		schedulable bool
	}{
		{name: "available with no snapshot", aggregate: true, eligible: true, schedulable: true},
		{name: "unavailable without an established cause"},
		{name: "ordinary host snapshot", aggregate: true, metadata: `{"Schedulable":true,"AutoPauseOnExpired":false,"ExpiresAt":null,"RateLimitResetAt":null,"OverloadUntil":null,"TempUnschedulableUntil":null,"Extra":null}`, eligible: true, schedulable: true},
		{name: "only stopped", metadata: `{"Schedulable":false}`, eligible: true},
		{name: "raw switch unexpectedly open", metadata: `{"Schedulable":true}`},
		{name: "stopped with account rate limit", metadata: `{"Schedulable":false,"RateLimitResetAt":"2026-12-01T08:00:01Z"}`},
		{name: "stopped with overload", metadata: `{"Schedulable":false,"overload_until":"2026-12-01T08:00:01Z"}`},
		{name: "stopped with temporary pause", metadata: `{"schedulable":false,"temp_unschedulable_until":"2026-12-01T08:00:01Z"}`},
		{name: "stopped at expiry with auto-pause", metadata: `{"Schedulable":false,"AutoPauseOnExpired":true,"ExpiresAt":"2026-12-01T08:00:00Z"}`},
		{name: "pause windows ended", metadata: `{"Schedulable":false,"RateLimitResetAt":"2026-12-01T08:00:00Z","OverloadUntil":"2026-12-01T07:59:00Z","TempUnschedulableUntil":"2026-12-01T07:59:59Z"}`, eligible: true},
		{name: "expiry without auto-pause", metadata: `{"Schedulable":false,"auto_pause_on_expired":false,"expires_at":"2026-12-01T07:59:59Z"}`, eligible: true},
		{name: "invalid time while stopped", metadata: `{"Schedulable":false,"RateLimitResetAt":"unknown"}`},
		{name: "invalid snapshot with available aggregate", aggregate: true, metadata: `{"Schedulable":`},
		{name: "conflicting json field aliases", metadata: `{"Schedulable":false,"schedulable":true}`},
		{name: "open switch with active model cooldown", aggregate: true, metadata: `{"Schedulable":true,"Extra":{"model_rate_limits":{"any-model":{"rate_limit_reset_at":"2026-12-01T08:00:01Z"}}}}`},
		{name: "closed switch with active credits cooldown", metadata: `{"Schedulable":false,"Extra":{"model_rate_limits":{"AICredits":{"rate_limit_reset_at":"2026-12-01T08:01:00Z"}}}}`},
		{name: "model cooldown ended", aggregate: true, metadata: `{"Schedulable":true,"Extra":{"model_rate_limits":{"any-model":{"rate_limit_reset_at":"2026-12-01T08:00:00Z"}}}}`, eligible: true, schedulable: true},
		{name: "malformed model cooldown", aggregate: true, metadata: `{"Schedulable":true,"Extra":{"model_rate_limits":{"any-model":{"rate_limit_reset_at":"unknown"}}}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			account := &pluginv1.AccountInfo{Id: 42, Platform: "openai", AccountType: "oauth", Status: "active", Schedulable: tc.aggregate, MetadataJson: []byte(tc.metadata)}
			eligible, schedulable := accountEligibility(account, now)
			if eligible != tc.eligible || schedulable != tc.schedulable {
				t.Fatalf("eligibility = (%t, %t), want (%t, %t)", eligible, schedulable, tc.eligible, tc.schedulable)
			}
		})
	}
}
