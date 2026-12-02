package check

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"time"
	"unicode"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const (
	codexModelsEndpoint = "https://chatgpt.com/backend-api/codex/models"
	// Match the bundled Sub2API host's fallback for an absent or invalid Version header.
	defaultCodexModelsVersion = "0.146.0"
	maxCodexModelsBody        = 2 << 20
)

var codexModelsVersionPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+){1,3}(-[0-9A-Za-z.]+)?$`)

// ModelCheckError distinguishes a missing model from an inconclusive catalog request.
type ModelCheckError struct {
	Unsupported bool
	Model       string
	Detail      string
}

func (e *ModelCheckError) Error() string {
	if e.Unsupported {
		return fmt.Sprintf("账号模型列表未包含 %s，已跳过检测", e.Model)
	}
	return fmt.Sprintf("无法确认账号是否支持 %s（%s），已跳过检测", e.Model, e.Detail)
}

// CheckModel checks the catalog of the same OAuth account and proxy used by Probe.
// A listed model may still be refused by the inference endpoint.
func CheckModel(ctx context.Context, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config) (string, error) {
	client, err := Client(identity.GetProxyUrl())
	if err != nil {
		return "", &ModelCheckError{Model: c.Model, Detail: err.Error()}
	}
	defer client.CloseIdleConnections()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return CheckModelAt(ctx, client, codexModelsEndpoint, identity, c)
}

// CheckModelAt uses an explicit endpoint and client for local test fixtures.
func CheckModelAt(ctx context.Context, client *http.Client, endpoint string, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config) (string, error) {
	model := strings.TrimSpace(c.Model)
	unknown := func(detail string) (string, error) {
		return "", &ModelCheckError{Model: model, Detail: detail}
	}
	if identity.GetToken() == "" {
		return unknown("账号出站身份不可用")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return unknown("无法构造模型列表请求")
	}
	for name, header := range identity.GetHeaders() {
		if strings.EqualFold(name, "If-None-Match") || strings.EqualFold(name, "If-Modified-Since") {
			continue
		}
		for _, value := range header.GetValues() {
			req.Header.Add(name, value)
		}
	}
	version := strings.TrimSpace(req.Header.Get("Version"))
	if len(version) > 64 || !codexModelsVersionPattern.MatchString(version) {
		version = defaultCodexModelsVersion
	}
	query := req.URL.Query()
	query.Set("client_version", version)
	req.URL.RawQuery = query.Encode()
	req.Header.Set("Version", version)
	req.Header.Set("Authorization", "Bearer "+identity.GetToken())
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache, no-store")
	req.Header.Set("Pragma", "no-cache")
	res, err := client.Do(req)
	if err != nil {
		return unknown("上游模型列表请求失败或超时")
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusOK {
		return unknown("模型列表查询失败，" + upstreamHTTPError(res, identity, c, config.Question{}).Error())
	}
	body, err := io.ReadAll(io.LimitReader(res.Body, maxCodexModelsBody+1))
	if err != nil {
		return unknown("无法读取上游模型列表")
	}
	if len(body) > maxCodexModelsBody {
		return unknown("上游模型列表超过大小限制")
	}
	var catalog struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &catalog); err != nil || catalog.Models == nil {
		return unknown("上游模型列表格式无效")
	}
	key := modelAliasKey(model)
	var alias string
	var exact, ambiguous bool
	for _, item := range catalog.Models {
		slug := item.Slug
		if slug == "" || len(slug) > 160 || strings.ContainsFunc(slug, unicode.IsSpace) || strings.ContainsFunc(slug, unicode.IsControl) {
			return unknown("上游模型列表包含无效的模型 ID")
		}
		if slug == model {
			exact = true
		}
		if key != "" && modelAliasKey(slug) == key {
			if alias != "" && alias != slug {
				ambiguous = true
			}
			alias = slug
		}
	}
	if exact {
		return model, nil
	}
	if ambiguous {
		return unknown("检测模型别名对应多项，请填写准确的模型 ID")
	}
	if alias != "" {
		return alias, nil
	}
	return "", &ModelCheckError{Unsupported: true, Model: model}
}

// Match spelling variants such as gpt6.2sol while preserving dots and version numbers.
func modelAliasKey(model string) string {
	return strings.Map(func(r rune) rune {
		switch {
		case r == '-' || r == '_' || unicode.IsSpace(r):
			return -1
		case r >= 'A' && r <= 'Z':
			return r + ('a' - 'A')
		default:
			return r
		}
	}, model)
}
