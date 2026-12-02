package combined

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/guard"
)

func TestNewerRelease(t *testing.T) {
	for _, tc := range []struct {
		latest, current string
		want            bool
	}{
		{"v0.3.13", "v0.3.12", true},
		{"v0.3.9", "v0.3.12", false},
		{"v0.3.12", "v0.3.19", false},
		{"v0.3.12", "v0.3.12", false},
		{"v0.12.1", "v0.3.99", true},
		{"v1.0.0", "v0.99.99", true},
		{"v0.3.99999999999999999999", "v0.3.12", true},
		{"v0.3.13-beta.1", "v0.3.12", false},
		{"v0.03.13", "v0.3.12", false},
		{"v0.4", "v0.3.12", false},
	} {
		if got := newerRelease(tc.latest, tc.current); got != tc.want {
			t.Errorf("newerRelease(%q, %q) = %t, want %t", tc.latest, tc.current, got, tc.want)
		}
	}
}

type releaseRoundTripper func(*http.Request) (*http.Response, error)

func (roundTrip releaseRoundTripper) RoundTrip(request *http.Request) (*http.Response, error) {
	return roundTrip(request)
}

func stubRelease(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestFetchLatestRelease(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		want   string
		failed bool
	}{
		{"stable", 200, `{"tag_name":"v0.3.13","html_url":"https://example.test/untrusted-link","draft":false,"prerelease":false}`, "v0.3.13", false},
		{"draft", 200, `{"tag_name":"v0.3.13","draft":true}`, "", false},
		{"prerelease", 200, `{"tag_name":"v0.3.13-rc.1","prerelease":true}`, "", false},
		{"missing", 404, `{"message":"Not Found"}`, "", false},
		{"invalid tag", 200, `{"tag_name":"//example.test"}`, "", true},
		{"invalid JSON", 200, `{`, "", true},
		{"redirect", 302, "", "", true},
		{"rate limit", 403, `{"message":"rate limit"}`, "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			client := &http.Client{Transport: releaseRoundTripper(func(req *http.Request) (*http.Response, error) {
				if req.Method != http.MethodGet || req.URL.String() != latestReleaseAPI {
					t.Fatalf("unexpected release request: %s %s", req.Method, req.URL)
				}
				if req.Header.Get("Authorization") != "" || req.Header.Get("Accept") != "application/vnd.github+json" {
					t.Fatal("release check sent unexpected request headers")
				}
				return stubRelease(tc.status, tc.body), nil
			})}
			got, err := fetchLatestRelease(context.Background(), client)
			if got != tc.want || (err != nil) != tc.failed {
				t.Fatalf("fetchLatestRelease got %q, error %v, want %q, error %t", got, err, tc.want, tc.failed)
			}
		})
	}
}

func TestUpdateCheckerRetainsLastKnownReleaseOnFailure(t *testing.T) {
	c := &updateChecker{}
	status, body := 200, `{"tag_name":"v`+guard.Version+`"}`
	client := &http.Client{Transport: releaseRoundTripper(func(*http.Request) (*http.Response, error) {
		return stubRelease(status, body), nil
	})}
	c.refresh(context.Background(), client)
	if current := c.snapshot(); current.CurrentVersion != guard.Version || current.LatestVersion != guard.Version || current.HasUpdate || current.Error != "" {
		t.Fatalf("the installed release should already be up to date: %+v", current)
	}
	status, body = 200, `{"tag_name":"v999.1.7","html_url":"https://example.test/untrusted-link"}`
	if delay := c.refresh(context.Background(), client); delay != updateInterval {
		t.Fatalf("successful refresh interval %v, want %v", delay, updateInterval)
	}
	got := c.snapshot()
	if got.Checking || got.CurrentVersion != guard.Version || got.LatestVersion != "999.1.7" || !got.HasUpdate || got.ReleaseURL != releasePage+"v999.1.7" || got.LastChecked == "" || got.Error != "" {
		t.Fatalf("unexpected update snapshot: %+v", got)
	}
	status, body = 403, ""
	if delay := c.refresh(context.Background(), client); delay != updateRetry {
		t.Fatalf("failed refresh interval %v, want %v", delay, updateRetry)
	}
	stale := c.snapshot()
	if stale.Checking || !stale.HasUpdate || stale.LatestVersion != got.LatestVersion || stale.ReleaseURL != got.ReleaseURL || stale.Error == "" {
		t.Fatalf("failed check discarded the last known release: %+v", stale)
	}
	status = 404
	c.refresh(context.Background(), client)
	if empty := c.snapshot(); empty.Checking || empty.HasUpdate || empty.LatestVersion != "" || empty.ReleaseURL != "" || empty.LastChecked == "" || empty.Error != "" {
		t.Fatalf("expected a completed check with no official releases: %+v", empty)
	}
}

func TestHealthReadsUpdateSnapshotDuringBackgroundCheck(t *testing.T) {
	p := New()
	t.Cleanup(p.Close)
	ctx := context.Background()
	getUpdate := func() updateInfo {
		t.Helper()
		response, err := p.Health(ctx, &pluginv1.HealthRequest{})
		if err != nil || !response.GetHealthy() {
			t.Fatalf("unexpected health response: %v, %v", response, err)
		}
		var status struct {
			Update updateInfo `json:"update_info"`
		}
		if err := json.Unmarshal([]byte(response.GetStatusJson()), &status); err != nil {
			t.Fatal(err)
		}
		return status.Update
	}
	if initial := getUpdate(); initial.CurrentVersion != guard.Version || initial.Checking || initial.LastChecked != "" {
		t.Fatalf("health before host binding must remain passive: %+v", initial)
	}

	var requests atomic.Int32
	started, done := make(chan struct{}), make(chan struct{})
	client := &http.Client{Transport: releaseRoundTripper(func(req *http.Request) (*http.Response, error) {
		if requests.Add(1) != 1 {
			return nil, errors.New("unexpected duplicate release check")
		}
		close(started)
		<-req.Context().Done()
		close(done)
		return nil, req.Context().Err()
	})}
	p.updates.start(client)
	p.updates.start(client)
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("background check did not start")
	}
	if checking := getUpdate(); !checking.Checking || checking.LastChecked != "" || requests.Load() != 1 {
		t.Fatalf("unexpected in-flight status or extra request: %+v, requests %d", checking, requests.Load())
	}
	p.Close()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("closing the plugin did not cancel the background request")
	}
}
