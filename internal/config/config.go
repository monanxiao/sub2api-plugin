package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"
)

type Question struct {
	Name          string `json:"name"`
	Prompt        string `json:"prompt"`
	Answer        string `json:"answer"`
	Match         string `json:"match"`
	CaseSensitive bool   `json:"case_sensitive"`
}
type Config struct {
	Enabled               bool       `json:"enabled"`
	Schedule              string     `json:"schedule"`
	ScheduleMode          string     `json:"schedule_mode"`
	IntervalMinutes       int        `json:"interval_minutes"`
	DailyTimes            []string   `json:"daily_times"`
	Timezone              string     `json:"timezone"`
	Model                 string     `json:"model"`
	AccountIDs            []int64    `json:"account_ids"`
	ManualAccountIDs      []int64    `json:"manual_account_ids"`
	ManualRequestID       string     `json:"manual_request_id"`
	ManualRuntimeID       string     `json:"manual_runtime_id"`
	ClearRecordsRequestID string     `json:"clear_records_request_id,omitempty"`
	ClearRecordsRuntimeID string     `json:"clear_records_runtime_id,omitempty"`
	ClearRecordsKind      string     `json:"clear_records_kind,omitempty"`
	RefreshRequestID      string     `json:"refresh_request_id,omitempty"`
	RefreshRuntimeID      string     `json:"refresh_runtime_id,omitempty"`
	Scope                 string     `json:"scope"`
	QuestionPolicy        string     `json:"question_policy"`
	RequestErrorPolicy    string     `json:"request_error_policy"`
	TimeoutSeconds        int        `json:"timeout_seconds"`
	ConsecutiveFailures   int        `json:"consecutive_failures"`
	DisableOnFailure      bool       `json:"disable_on_failure"`
	AdminBaseURL          string     `json:"admin_base_url"`
	AdminAPIKey           string     `json:"admin_api_key"`
	MaxHistory            int        `json:"max_history"`
	Questions             []Question `json:"questions"`
}

func Default() Config {
	return Config{
		Schedule: "0 * * * *", Timezone: "Asia/Shanghai", Model: "gpt-5", AccountIDs: []int64{},
		ManualAccountIDs: []int64{},
		ScheduleMode:     "cron", IntervalMinutes: 60, DailyTimes: []string{"08:00"}, Scope: "all", QuestionPolicy: "all", RequestErrorPolicy: "record",
		TimeoutSeconds: 120, ConsecutiveFailures: 1, DisableOnFailure: true, AdminBaseURL: "http://127.0.0.1:8080", MaxHistory: 100,
		Questions: []Question{{Name: "乘法", Prompt: "只输出17乘以19的十进制结果，不要解释。", Answer: "323", Match: "exact", CaseSensitive: true}},
	}
}

var commandRequestID = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{7,79}$`)
var commandRuntimeID = regexp.MustCompile(`^[a-zA-Z0-9-]{8,80}$`)

func Parse(data []byte) (Config, error) {
	c := Default()
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte("{}")
	}
	if bytes.TrimSpace(data)[0] != '{' {
		return c, errors.New("配置必须是 JSON 对象")
	}
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	// Decode the old selector for compatibility and leave it out of Config.
	input := struct {
		*Config
		LegacyRunnerHostname json.RawMessage `json:"runner_hostname"`
	}{Config: &c}
	if err := d.Decode(&input); err != nil {
		return c, errors.New("配置字段或类型无效")
	}
	if err := d.Decode(new(any)); err != io.EOF {
		return c, errors.New("配置尾部存在多余数据")
	}
	// v0.2 always checks the whole login directory, including newly added accounts.
	// Accept legacy fields only for config migration; they no longer limit coverage.
	c.Scope = "all"
	c.AccountIDs = []int64{}
	if c.ManualRequestID != "" && !commandRequestID.MatchString(c.ManualRequestID) {
		return c, errors.New("立即检测请求编号无效")
	}
	if c.ManualRuntimeID != "" && !commandRuntimeID.MatchString(c.ManualRuntimeID) {
		return c, errors.New("立即检测运行实例编号无效")
	}
	if c.ClearRecordsRequestID != "" || c.ClearRecordsRuntimeID != "" || c.ClearRecordsKind != "" {
		if c.ManualRequestID != "" || c.ManualRuntimeID != "" {
			return c, errors.New("不能同时提交立即检测与清空记录")
		}
		if !commandRequestID.MatchString(c.ClearRecordsRequestID) || !commandRuntimeID.MatchString(c.ClearRecordsRuntimeID) {
			return c, errors.New("清空记录请求编号或运行实例编号无效")
		}
		if c.ClearRecordsKind != "history" && c.ClearRecordsKind != "quarantine" {
			return c, errors.New("清空记录类型无效")
		}
	}
	if c.RefreshRequestID != "" || c.RefreshRuntimeID != "" {
		if c.ManualRequestID != "" || c.ManualRuntimeID != "" || len(c.ManualAccountIDs) != 0 || c.ClearRecordsRequestID != "" {
			return c, errors.New("账号目录刷新必须单独提交")
		}
		if !commandRequestID.MatchString(c.RefreshRequestID) || !commandRuntimeID.MatchString(c.RefreshRuntimeID) {
			return c, errors.New("账号目录刷新请求编号或运行实例编号无效")
		}
	}
	if len(c.ManualAccountIDs) > 10000 {
		return c, errors.New("立即检测账号过多")
	}
	manualSeen := map[int64]bool{}
	for _, id := range c.ManualAccountIDs {
		if id <= 0 || manualSeen[id] {
			return c, errors.New("立即检测账号 ID 必须是不重复正整数")
		}
		manualSeen[id] = true
	}
	if c.QuestionPolicy != "all" && c.QuestionPolicy != "any" {
		return c, errors.New("题目判定方式必须为 all 或 any")
	}
	if c.RequestErrorPolicy != "record" && c.RequestErrorPolicy != "fail_round" {
		return c, errors.New("请求异常处理方式必须为 record 或 fail_round")
	}
	if c.IntervalMinutes < 1 || c.IntervalMinutes > 10080 {
		return c, errors.New("检测间隔必须在 1–10080 分钟之间")
	}
	if len(c.DailyTimes) == 0 || len(c.DailyTimes) > 48 {
		return c, errors.New("每天需要设置 1–48 个检测时间")
	}
	seenTimes := map[string]bool{}
	for _, slot := range c.DailyTimes {
		if len(slot) != 5 || slot[2] != ':' || slot[0] < '0' || slot[0] > '9' || slot[1] < '0' || slot[1] > '9' || slot[3] < '0' || slot[3] > '9' || slot[4] < '0' || slot[4] > '9' {
			return c, errors.New("每日时间格式应为 HH:MM")
		}
		h, e1 := strconv.Atoi(slot[:2])
		m, e2 := strconv.Atoi(slot[3:])
		if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 || seenTimes[slot] {
			return c, errors.New("每日时间无效或重复")
		}
		seenTimes[slot] = true
	}
	sort.Strings(c.DailyTimes)
	if c.TimeoutSeconds < 5 || c.TimeoutSeconds > 600 {
		return c, errors.New("超时必须在 5–600 秒之间")
	}
	if c.ConsecutiveFailures < 1 || c.ConsecutiveFailures > 20 {
		return c, errors.New("连续失败次数必须在 1–20 之间")
	}
	if c.MaxHistory < 1 || c.MaxHistory > 200 {
		return c, errors.New("历史条数必须在 1–200 之间")
	}
	if len(c.AccountIDs) > 10000 {
		return c, errors.New("账号 ID 过多")
	}
	seen := map[int64]bool{}
	for _, id := range c.AccountIDs {
		if id <= 0 || seen[id] {
			return c, errors.New("账号 ID 必须为不重复的正整数")
		}
		seen[id] = true
	}
	if len(c.Questions) == 0 || len(c.Questions) > 30 {
		return c, errors.New("需要 1–30 道检测题")
	}
	for i, q := range c.Questions {
		if strings.TrimSpace(q.Prompt) == "" || strings.TrimSpace(q.Answer) == "" || strings.TrimSpace(q.Name) == "" {
			return c, fmt.Errorf("第 %d 题的名称、问题、答案不能为空", i+1)
		}
		if len(q.Name) > 120 || len(q.Prompt) > 8000 || len(q.Answer) > 2000 {
			return c, fmt.Errorf("第 %d 题内容过长", i+1)
		}
		switch q.Match {
		case "exact", "contains":
		case "regex":
			if _, err := q.regex(); err != nil {
				return c, fmt.Errorf("第 %d 题的正则表达式无效", i+1)
			}
		default:
			return c, errors.New("匹配方式只能为 exact、contains 或 regex")
		}
	}
	if len(c.Model) == 0 || len(c.Model) > 160 || strings.ContainsAny(c.Model, "\r\n") {
		return c, errors.New("模型名称无效")
	}
	if _, err := c.Cron(); err != nil {
		return c, err
	}
	u, err := url.Parse(c.AdminBaseURL)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Path != "" && u.Path != "/" {
		return c, errors.New("管理 API 地址必须是站点根地址")
	}
	if u.Scheme != "https" {
		host := u.Hostname()
		ip := net.ParseIP(host)
		if u.Scheme != "http" || !(host == "localhost" || ip != nil && ip.IsLoopback()) {
			return c, errors.New("管理 API 需要 HTTPS；同容器回环地址允许 HTTP")
		}
	}
	c.AdminBaseURL = strings.TrimRight(c.AdminBaseURL, "/")
	c.AdminAPIKey = strings.TrimSpace(c.AdminAPIKey)
	if strings.ContainsAny(c.AdminAPIKey, "\r\n") || len(c.AdminAPIKey) > 1024 {
		return c, errors.New("管理密钥格式无效")
	}
	if c.Enabled && c.DisableOnFailure && c.AdminAPIKey == "" {
		return c, errors.New("开启自动停止调度时必须填写管理员访问密钥")
	}
	return c, nil
}
func (c Config) Cron() (cron.Schedule, error) {
	loc, err := time.LoadLocation(c.Timezone)
	if err != nil {
		return nil, errors.New("时区无效")
	}
	switch c.ScheduleMode {
	case "interval":
		if c.IntervalMinutes < 1 || c.IntervalMinutes > 10080 {
			return nil, errors.New("检测间隔必须在 1–10080 分钟之间")
		}
		return intervalSchedule{time.Duration(c.IntervalMinutes) * time.Minute}, nil
	case "daily":
		if len(c.DailyTimes) == 0 {
			return nil, errors.New("请设置每日检测时间")
		}
		return dailySchedule{loc, c.DailyTimes}, nil
	case "cron":
	default:
		return nil, errors.New("检测计划必须为 interval、daily 或 cron")
	}
	if strings.Contains(c.Schedule, "TZ=") || strings.HasPrefix(c.Schedule, "@") {
		return nil, errors.New("使用五字段 Cron 表达式；时区单独设置")
	}
	s, err := cron.ParseStandard(c.Schedule)
	if err != nil {
		return nil, errors.New("Cron 表达式无效，应为：分 时 日 月 周")
	}
	if spec, ok := s.(*cron.SpecSchedule); ok {
		spec.Location = loc
	}
	if s.Next(time.Now()).IsZero() {
		return nil, errors.New("Cron 没有下次执行时间")
	}
	return s, nil
}

type intervalSchedule struct{ duration time.Duration }

func (s intervalSchedule) Next(t time.Time) time.Time { return t.Truncate(time.Minute).Add(s.duration) }

type dailySchedule struct {
	loc   *time.Location
	slots []string
}

func (s dailySchedule) Next(t time.Time) time.Time {
	local := t.In(s.loc)
	var earliest time.Time
	for day := 0; day < 370; day++ {
		date := local.AddDate(0, 0, day)
		for _, slot := range s.slots {
			if len(slot) != 5 {
				continue
			}
			h, e1 := strconv.Atoi(slot[:2])
			m, e2 := strconv.Atoi(slot[3:])
			if e1 != nil || e2 != nil || h < 0 || h > 23 || m < 0 || m > 59 {
				continue
			}
			candidate := time.Date(date.Year(), date.Month(), date.Day(), h, m, 0, 0, s.loc)
			if candidate.Hour() != h || candidate.Minute() != m {
				continue
			}
			if candidate.After(t) && (earliest.IsZero() || candidate.Before(earliest)) {
				earliest = candidate
			}
		}
		if !earliest.IsZero() {
			return earliest
		}
	}
	return time.Time{}
}
func (q Question) regex() (*regexp.Regexp, error) {
	p := q.Answer
	if !q.CaseSensitive {
		p = "(?i)" + p
	}
	return regexp.Compile(p)
}
func (q Question) Matches(answer string) bool {
	a, b := strings.TrimSpace(answer), strings.TrimSpace(q.Answer)
	if q.Match == "regex" {
		r, err := q.regex()
		return err == nil && r.MatchString(a)
	}
	if !q.CaseSensitive {
		a, b = strings.ToLower(a), strings.ToLower(b)
	}
	if q.Match == "contains" {
		return strings.Contains(a, b)
	}
	return a == b
}
