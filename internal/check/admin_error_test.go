package check

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestAdminDisableReportsFailureStageAndHTTPStatus(t *testing.T) {
	const (
		accountPath = "/api/v1/admin/accounts/7"
		stopPath    = accountPath + "/schedulable"
		key         = "adm_sc_fixture_secret_not_for_logs"
		token       = "fixture_oauth_token_not_for_logs"
	)
	tests := []struct {
		name          string
		failureAt     int
		status        int
		contentType   string
		body          string
		kind          string
		wantRequests  []string
		wantInMessage []string
		unverified    bool
	}{
		{
			name: "masked account 404", failureAt: 0, status: http.StatusNotFound,
			contentType: "application/json", body: `{"code":404,"message":"账户不存在"}`,
			kind: "account_unavailable", wantRequests: []string{"GET " + accountPath},
			wantInMessage: []string{"尚未提交停止调度", "分组", "OpenAI", "OAuth", "未分组"},
		},
		{
			name: "English masked account 404", failureAt: 0, status: http.StatusNotFound,
			contentType: "application/json", body: `{"code":404,"message":"Account not found"}`,
			kind: "account_unavailable", wantRequests: []string{"GET " + accountPath},
			wantInMessage: []string{"尚未提交停止调度", "分组"},
		},
		{
			name: "reverse proxy plain 404", failureAt: 0, status: http.StatusNotFound,
			contentType: "text/plain", body: "404 page not found",
			kind: "route_not_found", wantRequests: []string{"GET " + accountPath},
			wantInMessage: []string{"尚未提交停止调度", "接口路径", "反向代理"},
		},
		{
			name: "invalid management key", failureAt: 0, status: http.StatusUnauthorized,
			contentType: "application/json", body: `{"message":"unauthorized"}`,
			kind: "unauthorized", wantRequests: []string{"GET " + accountPath},
			wantInMessage: []string{"尚未提交停止调度"},
		},
		{
			name: "POST denied by permission", failureAt: 1, status: http.StatusForbidden,
			contentType: "application/json", body: `{"message":"管理密钥未获此操作权限"}`,
			kind: "forbidden", wantRequests: []string{"GET " + accountPath, "POST " + stopPath},
			wantInMessage: []string{"提交账号 #7 停止调度被拒绝"},
		},
		{
			name: "POST gateway error leaves result uncertain", failureAt: 1, status: http.StatusBadGateway,
			contentType: "text/plain", body: "bad gateway",
			wantRequests:  []string{"GET " + accountPath, "POST " + stopPath},
			wantInMessage: []string{"待核验"}, unverified: true,
		},
		{
			name: "verification GET error leaves result uncertain", failureAt: 2, status: http.StatusServiceUnavailable,
			contentType: "text/plain", body: "unavailable",
			wantRequests:  []string{"GET " + accountPath, "POST " + stopPath, "GET " + accountPath},
			wantInMessage: []string{"待核验"}, unverified: true,
		},
		{
			name: "response message cannot echo credentials", failureAt: 0, status: http.StatusNotFound,
			contentType: "application/json", body: `{"code":404,"message":"fixture-reflected-response ` + key + ` ` + token + `"}`,
			kind: "not_found", wantRequests: []string{"GET " + accountPath}, wantInMessage: []string{"尚未提交停止调度"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				index := len(requests)
				requests = append(requests, r.Method+" "+r.URL.Path)
				mu.Unlock()
				if index == tc.failureAt {
					w.Header().Set("Content-Type", tc.contentType)
					w.WriteHeader(tc.status)
					_, _ = fmt.Fprint(w, tc.body)
					return
				}
				w.Header().Set("Content-Type", "application/json")
				if r.Method == http.MethodPost {
					_, _ = fmt.Fprint(w, `{"code":0,"data":{"id":7}}`)
					return
				}
				_, _ = fmt.Fprint(w, `{"code":0,"data":{"id":7,"platform":"openai","type":"oauth","schedulable":true}}`)
			}))
			t.Cleanup(server.Close)
			client, err := Client("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			admin := Admin{Client: client, BaseURL: server.URL, Key: key}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			err = admin.Disable(ctx, 7)
			if err == nil {
				t.Fatal("management failure reported success")
			}
			mu.Lock()
			gotRequests := append([]string(nil), requests...)
			mu.Unlock()
			if !reflect.DeepEqual(gotRequests, tc.wantRequests) {
				t.Fatalf("management requests = %v, want %v", gotRequests, tc.wantRequests)
			}
			if got := errors.Is(err, ErrUnverified); got != tc.unverified {
				t.Fatalf("error uncertainty = %t, want %t: %v", got, tc.unverified, err)
			}
			operation := tc.wantRequests[tc.failureAt]
			method, path, _ := strings.Cut(operation, " ")
			if tc.kind != "" {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Status != tc.status || apiErr.Method != method || apiErr.Path != path || apiErr.Kind != tc.kind {
					t.Fatalf("wrong structured error for %s, got %+v, %v", operation, apiErr, err)
				}
			}
			message := err.Error()
			for _, fragment := range append([]string{operation, fmt.Sprint(tc.status)}, tc.wantInMessage...) {
				if !strings.Contains(message, fragment) {
					t.Errorf("error is missing %q: %v", fragment, err)
				}
			}
			if !tc.unverified && strings.Contains(message, "待核验") {
				t.Errorf("an explicit rejection was marked unverified: %v", err)
			}
			for _, raw := range []string{key, token, "fixture-reflected-response", server.URL} {
				if strings.Contains(message, raw) {
					t.Error("management error exposed raw response or address data")
				}
			}
		})
	}
}
