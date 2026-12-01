package recovery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"time"
)

type Account struct {
	ID                int64           `json:"id"`
	Name              string          `json:"name"`
	Platform          string          `json:"platform"`
	Type              string          `json:"type"`
	Status            string          `json:"status"`
	ErrorMessage      string          `json:"error_message"`
	Schedulable       bool            `json:"schedulable"`
	IsShadow          bool            `json:"is_shadow"`
	ParentID          *int64          `json:"parent_account_id"`
	ExpiresAt         *int64          `json:"expires_at"`
	AutoPause         bool            `json:"auto_pause_on_expired"`
	TempReason        string          `json:"temp_unschedulable_reason"`
	TempUntil         *time.Time      `json:"temp_unschedulable_until"`
	RateUntil         *time.Time      `json:"rate_limit_reset_at"`
	OverloadUntil     *time.Time      `json:"overload_until"`
	CredentialsStatus map[string]bool `json:"credentials_status"`
	Credentials       struct {
		ExpiresAt        json.RawMessage `json:"expires_at"`
		Email            string          `json:"email"`
		ChatGPTAccountID string          `json:"chatgpt_account_id"`
		ChatGPTUserID    string          `json:"chatgpt_user_id"`
	} `json:"credentials"`
	ProxyID        *int64 `json:"proxy_id"`
	LoginRevision  string `json:"login_revision"`
	LoginAvailable *bool  `json:"login_available,omitempty"`
	LoginIssue     string `json:"login_issue,omitempty"`
}

type API struct {
	Client       *http.Client
	BaseURL, Key string
	Timeout      time.Duration
	HostOrigin   string
}

func NewLoginDirectory(base, key, hostOrigin string, timeout time.Duration) *API {
	tr := &http.Transport{DialContext: (&net.Dialer{Timeout: 15 * time.Second, KeepAlive: 30 * time.Second}).DialContext, ForceAttemptHTTP2: true, MaxIdleConns: 4, IdleConnTimeout: 60 * time.Second, TLSHandshakeTimeout: 15 * time.Second, ResponseHeaderTimeout: timeout}
	return &API{BaseURL: base, Key: key, HostOrigin: hostOrigin, Timeout: timeout, Client: &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}}
}

type APIError struct {
	Status     int
	Path, Kind string
}

func (e *APIError) Error() string {
	reason := "接口调用失败，请检查登录执行器日志"
	switch e.Kind {
	case "admin_auth":
		reason = "登录执行器令牌无效，或执行器没有宿主账号读取权限"
	case "not_found":
		reason = "账号不可访问或接口不存在，请检查登录执行器地址、版本及权限"
	case "network":
		reason = "接口超时或连接失败"
	case "invalid":
		reason = "接口响应格式无效"
	}
	return fmt.Sprintf("GET %s：HTTP %d，%s", e.Path, e.Status, reason)
}
func (a *API) Close() { a.Client.CloseIdleConnections() }
func (a *API) get(ctx context.Context, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, a.Timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.BaseURL+path, nil)
	if err != nil {
		return errors.New("登录执行器地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+a.Key)
	req.Header.Set("X-Host-Origin", a.HostOrigin)
	res, err := a.Client.Do(req)
	if err != nil {
		return &APIError{Path: path, Kind: "network"}
	}
	defer res.Body.Close()
	body, readErr := io.ReadAll(io.LimitReader(res.Body, 4*1024*1024+1))
	if readErr != nil || len(body) > 4*1024*1024 {
		return &APIError{Status: res.StatusCode, Path: path, Kind: "invalid"}
	}
	if res.StatusCode != http.StatusOK {
		e := &APIError{Status: res.StatusCode, Path: path}
		switch {
		case res.StatusCode == 401 || res.StatusCode == 403:
			e.Kind = "admin_auth"
		case res.StatusCode == 404:
			e.Kind = "not_found"
		}
		return e
	}
	var env struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	if json.Unmarshal(body, &env) != nil || env.Code == nil || *env.Code != 0 || len(env.Data) == 0 || string(env.Data) == "null" || json.Unmarshal(env.Data, out) != nil {
		return &APIError{Status: 200, Path: path, Kind: "invalid"}
	}
	return nil
}
func (a *API) List(ctx context.Context) ([]Account, error) {
	var all []Account
	seen := map[int64]bool{}
	// Collect the complete directory before creating any login job.
	for page := 1; page <= 1000; page++ {
		q := url.Values{"platform": {"openai"}, "type": {"oauth"}, "page": {fmt.Sprint(page)}, "page_size": {"100"}, "sort_by": {"id"}, "sort_order": {"asc"}}
		var data struct {
			Items []Account `json:"items"`
			Total int       `json:"total"`
		}
		if err := a.get(ctx, "/v1/accounts?"+q.Encode(), &data); err != nil {
			return nil, err
		}
		if data.Items == nil || data.Total < 0 {
			return nil, errors.New("账号目录返回无效分页数据")
		}
		added := 0
		for _, x := range data.Items {
			if x.ID <= 0 {
				return nil, errors.New("账号目录包含无效 ID")
			}
			if !seen[x.ID] {
				seen[x.ID] = true
				all = append(all, x)
				added++
			}
		}
		if len(all) >= data.Total {
			return all, nil
		}
		if added == 0 {
			return nil, errors.New("账号目录分页未推进，未执行恢复")
		}
	}
	return nil, errors.New("账号目录超过分页上限，未执行恢复")
}
func (a *API) Get(ctx context.Context, id int64) (Account, error) {
	var x Account
	err := a.get(ctx, fmt.Sprintf("/v1/accounts/%d", id), &x)
	if err == nil && (x.ID != id || x.Platform != "openai" || x.Type != "oauth") {
		err = errors.New("账号身份不匹配")
	}
	return x, err
}
