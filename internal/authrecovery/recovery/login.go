package recovery

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"

	"iqguard/internal/authrecovery/config"
)

type workerResult struct {
	RequestID string          `json:"request_id"`
	Email     string          `json:"email"`
	Profile   *AccountProfile `json:"profile"`
	OK        bool            `json:"ok"`
	AccountID int64           `json:"account_id"`
	JobID     string          `json:"job_id"`
	Result    string          `json:"result"`
	Code      string          `json:"code"`
	Retryable bool            `json:"retryable"`
	ProxyID   int64           `json:"proxy_id"`
}

func workerCall(ctx context.Context, c config.Config, method, path string, payload any) (workerResult, error) {
	var out workerResult
	var body io.Reader
	if payload != nil {
		b, _ := json.Marshal(payload)
		body = bytes.NewReader(b)
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(c.LoginTimeoutSeconds)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, c.LoginWorkerURL+path, body)
	if err != nil {
		return out, errors.New("登录执行器地址无效")
	}
	req.Header.Set("Authorization", "Bearer "+c.LoginWorkerToken)
	req.Header.Set("Content-Type", "application/json")
	tr := &http.Transport{Proxy: nil, TLSHandshakeTimeout: 15 * time.Second}
	defer tr.CloseIdleConnections()
	client := &http.Client{Transport: tr, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return out, errors.New("登录执行器连接失败或超时，登录结果待核验")
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(res.Body, 32769))
	if err != nil || len(raw) > 32768 || json.Unmarshal(raw, &out) != nil {
		return out, errors.New("登录执行器响应无效，登录结果待核验")
	}
	if res.StatusCode != 200 && out.Code == "" {
		return out, fmt.Errorf("登录执行器返回 HTTP %d，登录结果待核验", res.StatusCode)
	}
	return out, nil
}
func (r *Runner) login(ctx context.Context, c config.Config, a *API, x Account, previous Attempt) error {
	var id [16]byte
	if _, err := rand.Read(id[:]); err != nil {
		return errors.New("无法生成登录任务编号")
	}
	previous.Count++
	previous.JobID = hex.EncodeToString(id[:])
	previous.LoginRevision = x.LoginRevision
	previous.Phase = "logging_in"
	previous.Next = r.Now().Add(time.Duration(c.CooldownMinutes) * time.Minute)
	r.State.Attempts[x.ID] = previous
	if err := r.save(ctx); err != nil {
		return err
	}
	out, err := workerCall(ctx, c, "POST", "/v1/login", map[string]any{"job_id": previous.JobID, "account_id": x.ID, "host_origin": c.AdminBaseURL})
	return r.finishLogin(ctx, c, a, x, previous, out, err)
}
func (r *Runner) reconcileLogin(ctx context.Context, c config.Config, a *API, x Account, previous Attempt) error {
	out, err := workerCall(ctx, c, "GET", "/v1/jobs/"+previous.JobID, nil)
	if err != nil {
		return nil
	}
	if out.Result == "running" {
		return nil
	}
	return r.finishLogin(ctx, c, a, x, previous, out, nil)
}
func (r *Runner) finishLogin(ctx context.Context, c config.Config, a *API, x Account, previous Attempt, out workerResult, callErr error) error {
	if callErr != nil {
		previous.Phase = "pending"
		r.State.Attempts[x.ID] = previous
		r.record(x, previous, "pending", callErr.Error())
		return r.save(ctx)
	}
	if out.JobID != previous.JobID || out.AccountID != x.ID {
		previous.Phase = "pending"
		r.State.Attempts[x.ID] = previous
		r.record(x, previous, "pending", "登录执行器任务或账号身份不匹配，未重放登录")
		return r.save(ctx)
	}
	if out.OK && out.Result == "recovered" {
		current, err := a.Get(ctx, x.ID)
		if err == nil && current.Status == "active" && current.Schedulable && current.ErrorMessage == "" && current.TempReason == "" {
			delete(r.State.Attempts, x.ID)
			message := "已通过宿主网络直连登录、提交 TOTP、完成 OAuth 授权并核验宿主账号状态"
			if out.ProxyID > 0 {
				message = fmt.Sprintf("已通过代理 #%d 自动登录、提交 TOTP 并完成 OAuth 授权，宿主状态核验通过", out.ProxyID)
			}
			r.record(x, previous, "recovered", message)
			return r.save(ctx)
		}
		previous.Phase = "pending"
		r.State.Attempts[x.ID] = previous
		r.record(x, previous, "pending", "授权已完成，账号最终状态待核验")
		return r.save(ctx)
	}
	result, message := "login_failed", "自动登录失败，请查看登录执行器状态"
	previous.Phase = "retry"
	switch out.Code {
	case "credentials_missing", "email_missing", "identity_ambiguous", "credentials_ambiguous":
		_, message = loginGapReason(out.Code)
	case "human_verification":
		message = "登录出现人机验证，需要处理后重新尝试"
	case "invalid_credentials":
		message = "邮箱或密码未通过验证"
	case "totp_rejected":
		message = "TOTP 验证失败，请核对原始密钥和执行器时间"
	case "email_verification_required":
		message = "登录额外要求邮箱验证码，当前 TOTP 自动登录无法完成该步骤"
	case "identity_mismatch":
		message = "OAuth 返回的邮箱、用户或工作区与原账号不匹配，未回写凭据"
	case "admin_auth":
		message = "登录执行器的宿主管理密钥无权执行 OAuth 授权接口，需完整权限密钥"
	case "configuration":
		message = "登录执行器配置或宿主地址不匹配"
	case "proxy_required":
		message = "账号未绑定代理，已停止自动登录；请先在 sub2api 绑定代理"
	case "proxy_invalid", "proxy_expired":
		message = "账号代理已停用、过期或配置无效，已停止登录"
	case "proxy_unavailable", "proxy_or_browser_unavailable":
		message = "账号代理不可用或代理浏览器启动失败，未回退直连"
	case "direct_login_unavailable":
		message = "宿主网络直连失败或浏览器启动失败，请检查宿主网络和登录环境"
	case "proxy_mismatch", "proxy_legacy_config":
		message = "执行器代理配置与宿主账号不一致；请使用账号绑定代理或相同 proxy_id"
	case "proxy_changed":
		message = "登录期间账号代理配置已变化，未回写凭据"
	case "account_changed":
		message = "账号在登录期间被停用或发生其他状态变化，未回写凭据"
	case "account_banned", "user_banned":
		message = "上游明确返回账号封禁，已记录状态"
	case "account_deactivated", "user_deactivated", "account_disabled":
		message = "上游明确返回账号已停用，已记录状态"
	case "account_suspended", "user_suspended":
		message = "上游明确返回账号已暂停，已记录状态"
	case "outcome_unknown", "job_unknown":
		previous.Phase = "pending"
		result = "pending"
		message = "授权提交结果待核验，未重复发起登录"
	}
	if previous.Phase != "pending" {
		if out.Retryable && previous.Count < c.MaxAttempts {
			previous.Phase = "retry"
		} else {
			previous.Phase = "manual"
			result = "reauth_required"
		}
	}
	r.State.Attempts[x.ID] = previous
	r.record(x, previous, result, message)
	return r.save(ctx)
}
