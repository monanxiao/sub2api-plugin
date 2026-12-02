package plugin

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/authrecovery/config"
	"iqguard/internal/authrecovery/recovery"
)

func TestChangingHostOrKeyDiscardsOldAccountFactsAndKeepsReceipts(t *testing.T) {
	serve := func(plan string) *httptest.Server {
		return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			writePlatformPage(w, 1, 1, 1, `[{"id":7,"platform":"openai","type":"oauth","credentials":{"email":"one@example.test","plan_type":"`+plan+`"}}]`)
		}))
	}
	first, second := serve("free"), serve("pro")
	defer first.Close()
	defer second.Close()
	p := New()
	defer p.Close()
	c := config.Default()
	c.AdminBaseURL, c.AdminAPIKey = first.URL, "first-key"
	p.ApplyConfig(c)
	waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
	seed := func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.state.AccountScope = recovery.ConnectionFingerprint(c)
		p.state.Accounts = []recovery.AccountProfile{{ID: 7, Email: "one@example.test", PlanType: "plus"}}
		p.actionJobs = []*warehouseJob{{RequestID: "old-query", Status: "done"}}
		p.actionReceipts["old-query"] = config.ActionCommand{RequestID: "old-query"}
	}
	for _, change := range []func(){func() { c.AdminBaseURL = second.URL }, func() { c.AdminAPIKey = "second-key" }} {
		seed()
		change()
		p.ApplyConfig(c)
		view, _ := waitForPlatformHealth(t, p, func(v platformHealthView) bool { return v.Total != nil })
		response, err := p.Health(context.Background(), &pluginv1.HealthRequest{})
		if err != nil {
			t.Fatal(err)
		}
		var facts struct {
			Accounts []recovery.AccountProfile `json:"accounts"`
			Jobs     []warehouseJob            `json:"action_jobs"`
		}
		if json.Unmarshal([]byte(response.StatusJson), &facts) != nil || len(facts.Accounts) != 0 || len(facts.Jobs) != 0 || view.Rows[0].PlanType != "pro" {
			t.Fatalf("old connection facts survived: %s", response.StatusJson)
		}
		p.mu.Lock()
		_, receiptKept := p.actionReceipts["old-query"]
		p.mu.Unlock()
		if !receiptKept {
			t.Fatal("connection change lost command replay protection")
		}
	}
}
