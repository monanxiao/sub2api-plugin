package check

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"unicode"

	pluginv1 "github.com/Wei-Shaw/sub2api/pkg/pluginapi/v1"
	"iqguard/internal/config"
)

const maxUpstreamErrorBody = 16 * 1024

var (
	upstreamLabelPattern  = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\[\]-]{0,63}$`)
	upstreamSecretPattern = regexp.MustCompile(`(?i)\b(?:bearer|basic)\s+[^\s,;"']+|\b(?:sk-|adm_sc_)[a-z0-9_-]{8,}|\beyJ[a-z0-9_-]+\.[a-z0-9_-]+\.[a-z0-9_-]+\b|\b[a-z0-9._%+-]+@[a-z0-9.-]+\.[a-z]{2,}\b|\b[a-z][a-z0-9+.-]*://[^\s"'<>]+|\b(?:access_token|refresh_token|id_token|api[_-]?key|authorization|password)\s*[:=]\s*[^\s,;"']+`)
	upstreamMarkupPattern = regexp.MustCompile(`<\s*[!/a-zA-Z][^>]*>|&(?:lt|#0*60|#x0*3c);`)
)

// UpstreamError keeps a bounded, sanitized diagnostic for a failed upstream probe.
type UpstreamError struct {
	Status  int
	Model   string
	Code    string
	Type    string
	Param   string
	Message string

	stream           bool
	classified       bool
	modelUnavailable bool
}

func (e *UpstreamError) Error() string {
	result := fmt.Sprintf("上游 HTTP %d", e.Status)
	if e.stream {
		result += " 流式错误"
	}
	if e.Model != "" {
		result += "（模型 " + e.Model + "）"
	}
	var fields []string
	if e.Code != "" {
		fields = append(fields, "code="+e.Code)
	}
	if e.Type != "" && e.Type != e.Code {
		fields = append(fields, "type="+e.Type)
	}
	if e.Param != "" {
		fields = append(fields, "param="+e.Param)
	}
	if len(fields) > 0 {
		result += " [" + strings.Join(fields, " ") + "]"
	}
	if e.Message != "" {
		result += "：" + e.Message
	}
	return result
}

// IsModelUnavailable checks explicit model errors and known Codex account-plan
// rejections. An arbitrary 400, 403 or 404 cannot establish model availability.
func IsModelUnavailable(err error) bool {
	var upstream *UpstreamError
	if !errors.As(err, &upstream) || upstream == nil {
		return false
	}
	if upstream.classified {
		return upstream.modelUnavailable
	}
	return modelUnavailable(upstream.Status, upstream.stream, upstream.Code, upstream.Type, upstream.Param, upstream.Message)
}

func modelUnavailable(status int, stream bool, code, kind, param, message string) bool {
	if !stream {
		switch status {
		case http.StatusBadRequest, http.StatusForbidden, http.StatusNotFound, http.StatusUnprocessableEntity:
		default:
			return false
		}
	}
	for _, value := range []string{code, kind} {
		switch strings.ToLower(value) {
		case "model_not_found", "model_not_available", "model_not_supported", "unsupported_model", "invalid_model":
			return true
		}
	}
	message = strings.ToLower(message)
	// Codex also sends this rejection as a top-level detail, without type/code.
	if strings.Contains(message, "model is not supported when using codex") ||
		strings.Contains(message, "you do not have access to this model") ||
		strings.Contains(message, "you do not have access to the model") {
		return true
	}
	if !strings.EqualFold(param, "model") {
		return false
	}
	return strings.Contains(message, "model not found") || strings.Contains(message, "unknown model") ||
		strings.Contains(message, "model is not supported") || strings.Contains(message, "model is not available") ||
		strings.Contains(message, "model is not included in")
}

func upstreamHTTPError(response *http.Response, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) error {
	var body []byte
	if response.Body != nil {
		var err error
		body, err = io.ReadAll(io.LimitReader(response.Body, maxUpstreamErrorBody+1))
		if err != nil {
			body = nil
		}
	}
	return parseUpstreamError(response.StatusCode, false, body, identity, c, q)
}

func upstreamSSEError(body []byte, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) error {
	e := parseUpstreamError(http.StatusOK, true, body, identity, c, q)
	if e.Code == "" && e.Type == "" && e.Param == "" && e.Message == "" && !e.modelUnavailable {
		return errors.New("上游未完成检测回答")
	}
	return e
}

type upstreamErrorFields struct {
	Code    json.RawMessage `json:"code"`
	Type    json.RawMessage `json:"type"`
	Param   json.RawMessage `json:"param"`
	Message json.RawMessage `json:"message"`
}

func (f upstreamErrorFields) empty() bool {
	return upstreamString(f.Code) == "" && upstreamString(f.Type) == "" && upstreamString(f.Param) == "" && upstreamString(f.Message) == ""
}

func parseUpstreamError(status int, stream bool, body []byte, identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) *UpstreamError {
	redact := upstreamRedactor(identity, c, q)
	e := &UpstreamError{Status: status, Model: redact(c.Model, 160), stream: stream, classified: true}
	if len(body) == 0 || len(body) > maxUpstreamErrorBody {
		return e
	}
	var envelope struct {
		upstreamErrorFields
		Error    json.RawMessage `json:"error"`
		Detail   json.RawMessage `json:"detail"`
		Response struct {
			Error json.RawMessage `json:"error"`
		} `json:"response"`
	}
	if json.Unmarshal(body, &envelope) != nil {
		return e
	}
	var detail upstreamErrorFields
	// Failed Responses events wrap the error under response.error. Standalone
	// SSE error events can carry either an error object or fields at the root.
	if stream {
		_ = json.Unmarshal(envelope.Response.Error, &detail)
	}
	if detail.empty() {
		_ = json.Unmarshal(envelope.Error, &detail)
	}
	if stream && detail.empty() {
		detail = envelope.upstreamErrorFields
		detail.Type = nil // top-level type is the SSE event name
	}
	code, kind, param := upstreamString(detail.Code), upstreamString(detail.Type), upstreamString(detail.Param)
	var message string
	for _, raw := range []json.RawMessage{detail.Message, envelope.Detail, envelope.Message} {
		s := strings.TrimSpace(upstreamString(raw))
		// Some proxies nest HTML or an entire JSON document inside a string.
		if s != "" && !strings.HasPrefix(s, "{") && !strings.HasPrefix(s, "[") && !upstreamMarkupPattern.MatchString(s) {
			message = s
			break
		}
	}
	// A redacted answer such as "no" can alter an error code or the words
	// "not supported". Save the classification before removing secrets.
	e.modelUnavailable = modelUnavailable(status, stream, strings.TrimSpace(code), strings.TrimSpace(kind), strings.TrimSpace(param), strings.Join(strings.Fields(message), " "))
	label := func(value string) string {
		s := redact(value, 64)
		if !upstreamLabelPattern.MatchString(s) {
			return ""
		}
		return s
	}
	e.Code, e.Type, e.Param = label(code), label(kind), label(param)
	e.Message = redact(message, 400)
	return e
}

func upstreamString(raw json.RawMessage) string {
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}

func upstreamRedactor(identity *pluginv1.ResolveOutboundIdentityResponse, c config.Config, q config.Question) func(string, int) string {
	secrets := []string{identity.GetToken(), identity.GetProxyUrl(), c.AdminAPIKey, q.Prompt, q.Answer}
	if proxy, err := url.Parse(identity.GetProxyUrl()); err == nil && proxy.User != nil {
		password, _ := proxy.User.Password()
		secrets = append(secrets, proxy.User.String(), proxy.User.Username(), password)
	}
	for _, values := range identity.GetHeaders() {
		secrets = append(secrets, values.GetValues()...)
	}
	pairs := make([]string, 0, 4*len(secrets))
	sort.Slice(secrets, func(i, j int) bool { return len(secrets[i]) > len(secrets[j]) })
	for _, s := range secrets {
		if strings.TrimSpace(s) != "" {
			pairs = append(pairs, s, "[已隐藏]", strings.Join(strings.Fields(s), " "), "[已隐藏]")
		}
	}
	redactor := strings.NewReplacer(pairs...)
	return func(text string, limit int) string {
		text = redactor.Replace(text)
		text = upstreamSecretPattern.ReplaceAllString(text, "[已隐藏]")
		text = strings.Map(func(r rune) rune {
			if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
				return ' '
			}
			return r
		}, text)
		text = redactor.Replace(strings.Join(strings.Fields(text), " "))
		if runes := []rune(text); len(runes) > limit {
			return string(runes[:limit-1]) + "…"
		}
		return text
	}
}
