package config

import "testing"

func TestRefreshCommandNeedsRuntimeButNotWarehouseCredentials(t *testing.T) {
	const ids = `"action_request_id":"refresh-20261202-1","action_runtime_id":"runtime-fixture"`
	for _, tc := range []struct {
		raw   string
		valid bool
	}{
		{`{` + ids + `,"action_type":"refresh"}`, true},
		{`{` + ids + `,"action_type":"refresh","action_email":"one@example.test"}`, false},
		{`{"action_request_id":"refresh-20261202-1","action_type":"refresh"}`, false},
		{`{` + ids + `,"action_type":"plan"}`, false},
	} {
		_, err := Parse([]byte(tc.raw))
		if (err == nil) != tc.valid {
			t.Fatalf("valid=%v for %s: %v", tc.valid, tc.raw, err)
		}
	}
}
