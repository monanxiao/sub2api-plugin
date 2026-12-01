package config

import (
	"encoding/json"
	"testing"
	"time"
)

func TestParseAndSchedule(t *testing.T) {
	c, err := Parse([]byte("{}"))
	if err != nil {
		t.Fatal(err)
	}
	if c.Enabled || c.Schedule != "0 * * * *" || !c.DisableOnFailure {
		t.Fatal(c)
	}
	s, err := c.Cron()
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 29, 0, 2, 0, 0, time.UTC)
	if got := s.Next(now); !got.Equal(time.Date(2026, 11, 29, 1, 0, 0, 0, time.UTC)) {
		t.Fatal(got)
	}
	for _, raw := range []string{`{"unknown":true}`, `null`, `{} {}`, `{"timeout_seconds":0}`, `{"questions":[]}`, `{"timezone":"bad"}`, `{"schedule":"@every 1s"}`, `{"schedule":"* * * * * *"}`, `{"admin_base_url":"http://evil.test"}`, `{"enabled":true}`, `{"admin_base_url":"https://a.test/?key=x"}`} {
		if _, err := Parse([]byte(raw)); err == nil {
			t.Errorf("accepted %s", raw)
		}
	}
	c.Enabled = true
	c.AdminAPIKey = "adm_sc_fixture"
	b, _ := json.Marshal(c)
	if _, err := Parse(b); err != nil {
		t.Fatal(err)
	}
}
func TestMatch(t *testing.T) {
	for _, tc := range []struct {
		q     Question
		input string
		want  bool
	}{
		{Question{Answer: "323", Match: "exact", CaseSensitive: true}, " 323\n", true},
		{Question{Answer: "323", Match: "exact", CaseSensitive: true}, "答案323", false},
		{Question{Answer: "YES", Match: "exact"}, "yes", true},
		{Question{Answer: "ABC", Match: "contains", CaseSensitive: true}, "abc", false},
		{Question{Answer: "^ok[0-9]+$", Match: "regex"}, "OK12", true},
		{Question{Answer: "[", Match: "regex"}, "x", false},
	} {
		if got := tc.q.Matches(tc.input); got != tc.want {
			t.Errorf("%+v got %v", tc, got)
		}
	}
}
