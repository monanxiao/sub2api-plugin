package recovery

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"iqguard/internal/authrecovery/config"
)

func TestReadPlatformAccountsRequiresUniqueDirectoryEmail(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Method != http.MethodGet || r.URL.Path != "/api/v1/admin/accounts" || r.Header.Get("X-API-Key") != "fixture-key" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		switch page := r.URL.Query().Get("page"); page {
		case "1":
			fmt.Fprint(w, `{"code":0,"data":{"page":1,"pages":2,"total":8,"items":[
				{"id":1,"platform":"openai","type":"oauth","credentials":{"email":" Matched@Example.Test "},"extra":{"email":"matched@example.test"}},
				{"id":2,"platform":"openai","type":"oauth","credentials":{"email":"unimported@example.test"}},
				{"id":3,"platform":"openai","type":"oauth","credentials":{"email":" SHARED@example.test "}},
				{"id":4,"platform":"openai","type":"oauth","is_shadow":true,"parent_account_id":1,"credentials":{"email":"matched@example.test"}}
			]}}`)
		case "2":
			fmt.Fprint(w, `{"code":0,"data":{"page":2,"pages":2,"total":8,"items":[
				{"id":5,"platform":"openai","type":"oauth","extra":{"email":"shared@example.test"}},
				{"id":6,"platform":"openai","type":"oauth"},
				{"id":7,"platform":"openai","type":"oauth","credentials":{"email":"credential@example.test"},"extra":{"email":"extra@example.test"}},
				{"id":8,"platform":"openai","type":"oauth","credentials":{"email":"library-duplicate@example.test"}}
			]}}`)
		default:
			t.Errorf("unexpected directory page %q", page)
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	cfg := config.Default()
	cfg.AdminBaseURL = srv.URL
	cfg.AdminAPIKey = "fixture-key"
	cfg.LoginAccounts = []config.LoginAccount{
		{Email: " MATCHED@example.test "},
		{Email: "shared@example.test"},
		{Email: "credential@example.test"},
		{Email: "extra@example.test"},
		{Email: "library-duplicate@example.test"},
		{Email: " LIBRARY-DUPLICATE@example.test "},
	}
	rows, _, err := ReadPlatformAccounts(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	if count := requests.Load(); count != 2 {
		t.Fatalf("expected one GET per directory page, got %d requests", count)
	}
	want := []struct {
		id        int64
		email     string
		available bool
		issue     string
	}{
		{1, "matched@example.test", true, ""},
		{2, "unimported@example.test", false, "credentials_missing"},
		{3, "shared@example.test", false, "identity_ambiguous"},
		{5, "shared@example.test", false, "identity_ambiguous"},
		{6, "", false, "email_missing"},
		{7, "", false, "identity_ambiguous"},
		{8, "library-duplicate@example.test", false, "credentials_ambiguous"},
	}
	if len(rows) != len(want) {
		t.Fatalf("got %d rows, want %d", len(rows), len(want))
	}
	for i, expected := range want {
		row := rows[i]
		if row.ID != expected.id || row.Email != expected.email || row.LoginAvailable != expected.available || row.LoginIssue != expected.issue {
			t.Errorf("row %d: got ID %d, email %q, login available %t, issue %q; want %+v", i, row.ID, row.Email, row.LoginAvailable, row.LoginIssue, expected)
		}
	}
}
