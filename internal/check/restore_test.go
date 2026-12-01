package check

import (
	"context"
	"encoding/json"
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

func TestRestoreScheduling(t *testing.T) {
	const (
		accountPath   = "/api/v1/admin/accounts/7"
		writePath     = accountPath + "/schedulable"
		active        = `{"id":7,"platform":"openai","type":"oauth","status":"active","schedulable":true}`
		stopped       = `{"id":7,"platform":"openai","type":"oauth","status":"active","schedulable":false}`
		inactive      = `{"id":7,"platform":"openai","type":"oauth","status":"inactive","schedulable":false}`
		unknownSwitch = `{"id":7,"platform":"openai","type":"oauth","status":"active"}`
	)
	const expiredSuffix = `,"expires_at":946684800,"auto_pause_on_expired":`
	expired := strings.TrimSuffix(stopped, "}") + expiredSuffix + `true}`
	expiredButNotPaused := strings.TrimSuffix(stopped, "}") + expiredSuffix + `false}`
	for _, tc := range []struct {
		name, first, verified    string
		postStatus, verifyStatus int
		wantRequests             []string
		wantErr                  error
		wantMessage, wantAPIKind string
	}{
		{
			name: "restores only after reading the current switch and verifies after POST", first: stopped, verified: active,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath},
		},
		{
			name: "already enabled by operator", first: active,
			wantRequests: []string{"GET " + accountPath}, wantErr: ErrAlreadyEnabled,
		},
		{
			name: "account became inactive before POST", first: inactive,
			wantRequests: []string{"GET " + accountPath}, wantMessage: "当前状态非正常",
		},
		{
			name: "expired account configured to pause", first: expired,
			wantRequests: []string{"GET " + accountPath}, wantMessage: "已到期并启用到期停调度",
		},
		{
			name: "expired date does not block accounts without automatic pause", first: expiredButNotPaused,
			verified:     strings.Replace(expiredButNotPaused, `"schedulable":false`, `"schedulable":true`, 1),
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath},
		},
		{
			name: "expiration pause applies during verification", first: stopped,
			verified:     strings.Replace(expired, `"schedulable":false`, `"schedulable":true`, 1),
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath}, wantMessage: "已到期并启用到期停调度",
		},
		{
			name: "unknown switch before POST", first: unknownSwitch,
			wantRequests: []string{"GET " + accountPath}, wantMessage: "未返回账号调度开关",
		},
		{
			name: "status permission denied", first: stopped, postStatus: http.StatusForbidden,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath}, wantMessage: "恢复调度被拒绝", wantAPIKind: "forbidden",
		},
		{
			name: "POST fails ambiguously", first: stopped, postStatus: http.StatusBadGateway,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath}, wantErr: ErrRestoreUnverified, wantAPIKind: "unavailable",
		},
		{
			name: "verification GET fails", first: stopped, verifyStatus: http.StatusServiceUnavailable,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath}, wantErr: ErrRestoreUnverified, wantAPIKind: "unavailable",
		},
		{
			name: "verification switch is absent", first: stopped, verified: unknownSwitch,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath}, wantErr: ErrRestoreUnverified,
		},
		{
			name: "verification switch still off", first: stopped, verified: stopped,
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath}, wantMessage: "恢复调度请求未生效",
		},
		{
			name: "account became inactive during write", first: stopped, verified: strings.Replace(active, `"active"`, `"inactive"`, 1),
			wantRequests: []string{"GET " + accountPath, "POST " + writePath, "GET " + accountPath}, wantMessage: "当前状态非正常",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Header.Get("X-API-Key") != "adm_sc_fixture" {
					t.Error("missing management key")
				}
				mu.Lock()
				index := len(requests)
				requests = append(requests, r.Method+" "+r.URL.Path)
				mu.Unlock()
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					if index == 0 {
						fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.first)
					} else if tc.verifyStatus != 0 {
						w.WriteHeader(tc.verifyStatus)
					} else {
						fmt.Fprintf(w, `{"code":0,"data":%s}`, tc.verified)
					}
				case http.MethodPost:
					var body map[string]bool
					if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !reflect.DeepEqual(body, map[string]bool{"schedulable": true}) {
						t.Errorf("restore payload = %v, decode error = %v", body, err)
					}
					if tc.postStatus != 0 {
						w.WriteHeader(tc.postStatus)
					} else {
						fmt.Fprint(w, `{"code":0,"data":{"id":7,"schedulable":true}}`)
					}
				default:
					t.Errorf("unexpected method %s", r.Method)
				}
			}))
			t.Cleanup(server.Close)
			client, err := Client("")
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(client.CloseIdleConnections)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			admin := Admin{Client: client, BaseURL: server.URL, Key: "adm_sc_fixture"}
			err = admin.Restore(ctx, 7)
			switch {
			case tc.wantErr != nil:
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("restore error = %v, want %v", err, tc.wantErr)
				}
			case tc.wantMessage != "":
				if err == nil || errors.Is(err, ErrRestoreUnverified) || !strings.Contains(err.Error(), tc.wantMessage) {
					t.Fatalf("restore error = %v, want a definite failure with %q", err, tc.wantMessage)
				}
			default:
				if err != nil {
					t.Fatalf("restore error = %v, want nil", err)
				}
			}
			if tc.wantAPIKind != "" {
				var apiErr *APIError
				if !errors.As(err, &apiErr) || apiErr.Kind != tc.wantAPIKind {
					t.Fatalf("restore error = %v, want APIError with kind %q", err, tc.wantAPIKind)
				}
			}
			mu.Lock()
			defer mu.Unlock()
			if !reflect.DeepEqual(requests, tc.wantRequests) {
				t.Fatalf("management requests = %v, want %v", requests, tc.wantRequests)
			}
		})
	}
}
