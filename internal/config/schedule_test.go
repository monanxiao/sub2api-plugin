package config

import (
	"encoding/json"
	"fmt"
	"testing"
	"time"
)

func TestLegacyAccountScopeMigratesToAllAuthenticatedAccounts(t *testing.T) {
	for _, tc := range []struct {
		name string
		raw  string
	}{
		{"legacy account IDs", `{"enabled":true,"disable_on_failure":false,"account_ids":[31,12]}`},
		{"legacy empty list", `{"account_ids":[]}`},
		{"legacy missing list", `{}`},
		{"legacy explicit selection", `{"scope":"selected","account_ids":[42]}`},
		{"legacy explicit selection without IDs", `{"enabled":true,"disable_on_failure":false,"scope":"selected","account_ids":[]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			parsed, err := Parse([]byte(tc.raw))
			if err != nil {
				t.Fatal(err)
			}
			if parsed.Scope != "all" || len(parsed.AccountIDs) != 0 {
				t.Fatalf("scope = %q, account IDs = %v, want 'all' with no account filter", parsed.Scope, parsed.AccountIDs)
			}
			if parsed.ScheduleMode != "cron" || parsed.QuestionPolicy != "all" || parsed.RequestErrorPolicy != "record" {
				t.Fatalf("unexpected migrated defaults: %q, %q, %q", parsed.ScheduleMode, parsed.QuestionPolicy, parsed.RequestErrorPolicy)
			}
			data, err := json.Marshal(parsed)
			if err != nil {
				t.Fatal(err)
			}
			roundTrip, err := Parse(data)
			if err != nil || roundTrip.Scope != "all" || len(roundTrip.AccountIDs) != 0 {
				t.Fatalf("scope migration lost after save: %q, %v, err = %v", roundTrip.Scope, roundTrip.AccountIDs, err)
			}
		})
	}
}

func TestRejectInvalidScheduleAndPolicyConfiguration(t *testing.T) {
	invalid := []struct{ name, text string }{
		{"unknown schedule mode", `{"schedule_mode":"weekly"}`},
		{"negative interval", `{"schedule_mode":"interval","interval_minutes":-1}`},
		{"zero interval", `{"schedule_mode":"interval","interval_minutes":0}`},
		{"interval beyond a week", `{"schedule_mode":"interval","interval_minutes":10081}`},
		{"empty time list", `{"schedule_mode":"daily","daily_times":[]}`},
		{"time with seconds", `{"schedule_mode":"daily","daily_times":["08:00:15"]}`},
		{"time missing hour digit", `{"schedule_mode":"daily","daily_times":["8:00"]}`},
		{"time missing minute digit", `{"schedule_mode":"daily","daily_times":["08:0"]}`},
		{"time with signed hour", `{"schedule_mode":"daily","daily_times":["+8:00"]}`},
		{"time with signed minute", `{"schedule_mode":"daily","daily_times":["08:+0"]}`},
		{"invalid hour", `{"schedule_mode":"daily","daily_times":["24:00"]}`},
		{"invalid minute", `{"schedule_mode":"daily","daily_times":["08:60"]}`},
		{"repeated time", `{"schedule_mode":"daily","daily_times":["08:00","08:00"]}`},
		{"unknown question policy", `{"question_policy":"majority"}`},
		{"unknown request error policy", `{"request_error_policy":"ignore"}`},
	}
	for _, tc := range invalid {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(tc.text)); err == nil {
				t.Fatalf("configuration should be rejected: %s", tc.text)
			}
		})
	}
	c := Default()
	c.ScheduleMode = "daily"
	c.DailyTimes = nil
	for i := 0; i < 49; i++ {
		c.DailyTimes = append(c.DailyTimes, fmt.Sprintf("%02d:%02d", i/60, i%60))
	}
	data, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Parse(data); err == nil {
		t.Fatal("configuration accepted more than 48 daily times")
	}
}

func TestIntervalScheduleUsesConfiguredMinuteRange(t *testing.T) {
	start := time.Date(2026, time.November, 29, 15, 58, 42, 901, time.UTC)
	for _, minutes := range []int{1, 30, 1441, 10080} {
		t.Run(fmt.Sprint(minutes), func(t *testing.T) {
			c, err := Parse(fmt.Appendf(nil, `{"schedule_mode":"interval","interval_minutes":%d}`, minutes))
			if err != nil {
				t.Fatal(err)
			}
			s, err := c.Cron()
			if err != nil {
				t.Fatal(err)
			}
			want := start.Truncate(time.Minute).Add(time.Duration(minutes) * time.Minute)
			if got := s.Next(start); !got.Equal(want) || !got.After(start) {
				t.Fatalf("next = %s, want %s", got, want)
			}
			if got := s.Next(want); got.Sub(want) != time.Duration(minutes)*time.Minute {
				t.Fatalf("next = %s, want exact recurrence after %s", got, want)
			}
		})
	}
}

func TestDailyScheduleUsesLocalTimesAcrossMidnight(t *testing.T) {
	c, err := Parse([]byte(`{"schedule_mode":"daily","timezone":"Asia/Shanghai","daily_times":["18:30","00:10","07:25"]}`))
	if err != nil {
		t.Fatal(err)
	}
	s, err := c.Cron()
	if err != nil {
		t.Fatal(err)
	}
	start := time.Date(2026, time.November, 29, 15, 58, 41, 0, time.UTC)
	for _, expected := range []string{
		"2026-11-30T00:10:00+08:00",
		"2026-11-30T07:25:00+08:00",
		"2026-11-30T18:30:00+08:00",
		"2026-12-01T00:10:00+08:00",
	} {
		got := s.Next(start)
		if shifted := got.Format(time.RFC3339); shifted != expected || !got.After(start) {
			t.Fatalf("after %s next = %s, want %s", start, got, expected)
		}
		start = got
	}
}
