package combined

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync"
	"time"

	"iqguard/internal/guard"
)

const (
	latestReleaseAPI = "https://api.github.com/repos/monanxiao/sub2api-plugin/releases/latest"
	releasePage      = "https://github.com/monanxiao/sub2api-plugin/releases/tag/"
	updateInterval   = 6 * time.Hour
	updateRetry      = 15 * time.Minute
)

var releaseTag = regexp.MustCompile(`^v(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)\.(?:0|[1-9][0-9]*)$`)

var releaseClient = &http.Client{
	Timeout: 10 * time.Second,
	CheckRedirect: func(*http.Request, []*http.Request) error {
		return http.ErrUseLastResponse
	},
}

type updateInfo struct {
	CurrentVersion string `json:"current_version"`
	LatestVersion  string `json:"latest_version,omitempty"`
	HasUpdate      bool   `json:"has_update"`
	ReleaseURL     string `json:"release_url,omitempty"`
	Checking       bool   `json:"checking"`
	LastChecked    string `json:"last_checked,omitempty"`
	Error          string `json:"error,omitempty"`
}

type updateChecker struct {
	mu     sync.RWMutex
	status updateInfo
	cancel context.CancelFunc
}

func (c *updateChecker) snapshot() updateInfo {
	c.mu.RLock()
	status := c.status
	c.mu.RUnlock()
	status.CurrentVersion = guard.Version
	return status
}

// start and close run under the combined plugin's lifecycle lock.
func (c *updateChecker) start(client *http.Client) {
	if c.cancel != nil {
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	c.cancel = cancel
	go c.run(ctx, client)
}

func (c *updateChecker) close() {
	if c.cancel != nil {
		c.cancel()
	}
}

func (c *updateChecker) run(ctx context.Context, client *http.Client) {
	for ctx.Err() == nil {
		delay := c.refresh(ctx, client)
		timer := time.NewTimer(delay)
		select {
		case <-ctx.Done():
			timer.Stop()
			return
		case <-timer.C:
		}
	}
}

func (c *updateChecker) refresh(ctx context.Context, client *http.Client) time.Duration {
	c.mu.Lock()
	c.status.Checking = true
	c.mu.Unlock()

	version, err := fetchLatestRelease(ctx, client)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.status.Checking = false
	if ctx.Err() != nil {
		return updateRetry
	}
	c.status.LastChecked = time.Now().UTC().Format(time.RFC3339)
	if err != nil {
		c.status.Error = "无法获取 GitHub 最新版本"
		return updateRetry
	}
	c.status.Error = ""
	c.status.LatestVersion = strings.TrimPrefix(version, "v")
	c.status.HasUpdate = version != "" && newerRelease(version, "v"+guard.Version)
	c.status.ReleaseURL = ""
	if version != "" {
		c.status.ReleaseURL = releasePage + version
	}
	return updateInterval
}

func fetchLatestRelease(ctx context.Context, client *http.Client) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, latestReleaseAPI, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "iq-guard/"+guard.Version)
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return "", nil
	}
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("GitHub releases returned HTTP %d", resp.StatusCode)
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&release); err != nil {
		return "", err
	}
	if release.Draft || release.Prerelease {
		return "", nil
	}
	if !releaseTag.MatchString(release.Tag) {
		return "", errors.New("GitHub release tag is not a stable plugin version")
	}
	return release.Tag, nil
}

func newerRelease(latest, current string) bool {
	if !releaseTag.MatchString(latest) || !releaseTag.MatchString(current) {
		return false
	}
	currentParts := strings.Split(current[1:], ".")
	for i, part := range strings.Split(latest[1:], ".") {
		other := currentParts[i]
		if len(part) != len(other) {
			return len(part) > len(other)
		}
		if part != other {
			return part > other
		}
	}
	return false
}
