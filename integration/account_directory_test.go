package integration

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newIntegrationAccountDirectory(t *testing.T, host *hostFixture) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" ||
			r.URL.Query().Get("platform") != "openai" || r.URL.Query().Get("type") != "oauth" ||
			r.Header.Get("X-API-Key") != "fixture-directory-key" {
			t.Errorf("unexpected directory request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		host.mu.Lock()
		defer host.mu.Unlock()
		host.adminReads++
		items := make([]map[string]any, 0, len(host.accounts))
		for _, account := range host.accounts {
			item := map[string]any{"id": account.Id, "name": account.Name, "platform": account.Platform,
				"type": account.AccountType, "status": account.Status, "schedulable": account.Schedulable}
			var fields map[string]json.RawMessage
			if len(account.MetadataJson) != 0 {
				if err := json.Unmarshal(account.MetadataJson, &fields); err != nil {
					t.Errorf("decode fixture metadata: %v", err)
				}
			}
			for key, dest := range map[string]string{"Schedulable": "schedulable", "RateLimitResetAt": "rate_limit_reset_at"} {
				if raw, exists := fields[key]; exists {
					item[dest] = raw
				}
			}
			items = append(items, item)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"code": 0, "data": map[string]any{
			"items": items, "total": len(items), "page": 1, "pages": 1,
		}})
	}))
}
