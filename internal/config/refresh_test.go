package config

import (
	"strings"
	"testing"
)

func TestDirectoryRefreshCommandValidation(t *testing.T) {
	const command = `"refresh_request_id":"refresh-fixture","refresh_runtime_id":"runtime-fixture"`
	parsed, err := Parse([]byte(`{` + command + `}`))
	if err != nil || parsed.RefreshRequestID != "refresh-fixture" || parsed.RefreshRuntimeID != "runtime-fixture" {
		t.Fatalf("valid refresh command was lost: %s %s %v", parsed.RefreshRequestID, parsed.RefreshRuntimeID, err)
	}
	for _, tc := range []struct{ name, fields, message string }{
		{"runtime missing", `"refresh_request_id":"refresh-fixture"`, "编号无效"},
		{"request missing", `"refresh_runtime_id":"runtime-fixture"`, "编号无效"},
		{"invalid ID", strings.Replace(command, "refresh-fixture", "wrong#id", 1), "编号无效"},
		{"manual command", command + `,"manual_request_id":"manual-fixture"`, "单独提交"},
		{"manual targets", command + `,"manual_account_ids":[42]`, "单独提交"},
		{"clear command", command + `,"clear_records_request_id":"clear-fixture","clear_records_runtime_id":"runtime-fixture","clear_records_kind":"history"`, "单独提交"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Parse([]byte(`{` + tc.fields + `}`)); err == nil || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("expected %q, got %v", tc.message, err)
			}
		})
	}
}
