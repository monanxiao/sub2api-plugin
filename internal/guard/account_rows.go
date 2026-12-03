package guard

import "strings"

const (
	accountAbnormal         = "abnormal"
	accountCheckError       = "check_error"
	accountDegraded         = "degraded"
	accountExpired          = "expired"
	accountModelUnavailable = "model_unavailable"
	accountNormal           = "normal"
	accountOverloaded       = "overloaded"
	accountPaused           = "paused"
	accountRateLimited      = "rate_limited"
	accountCheckSkipped     = "skipped"
	accountUnchecked        = "unchecked"
	accountUnknown          = "unknown"
	accountUnsupported      = "unsupported"
)

// AccountRow combines the cached directory entry with the latest completed check.
type AccountRow struct {
	AccountView
	CanCheck        bool   `json:"can_check"`
	SkipReason      string `json:"skip_reason"`
	State           string `json:"state"`
	StateLabel      string `json:"state_label"`
	CheckState      string `json:"check_state"`
	CheckStateLabel string `json:"check_state_label"`
	CheckReason     string `json:"check_reason,omitempty"`
	LastCheckedAt   string `json:"last_checked_at"`
	LastResult      string `json:"last_result"`

	directorySignature [32]byte
}

func accountStateLabel(state string) string {
	switch state {
	case accountAbnormal:
		return "异常"
	case accountCheckError:
		return "检测异常"
	case accountDegraded:
		return "降智"
	case accountExpired:
		return "已到期"
	case accountModelUnavailable:
		return "模型未确认"
	case accountNormal:
		return "正常"
	case accountOverloaded:
		return "过载"
	case accountPaused:
		return "已停用"
	case accountRateLimited:
		return "限流"
	case accountUnchecked:
		return "未检测"
	case accountCheckSkipped:
		return "已跳过"
	case accountUnsupported:
		return "不支持检测"
	default:
		return "状态未知"
	}
}

type accountCheck struct {
	roundID string
	at      string
	result  string
	state   string
	reason  string
}

func skippedCheckReason(record Record) string {
	const prefix = "已跳过模型检测："
	action := strings.TrimSpace(record.Action)
	if reason, found := strings.CutPrefix(action, prefix); found {
		action = strings.TrimSpace(strings.TrimSuffix(reason, "，已跳过检测"))
		if action != "" {
			return action
		}
	}
	if reason := strings.TrimSpace(record.Error); reason != "" {
		return reason
	}
	switch action {
	case "已跳过", "已跳过检测", "已跳过模型检测":
		return ""
	default:
		return action
	}
}

func latestAccountChecks(history []Record) map[int64]accountCheck {
	latest := make(map[int64]accountCheck)
	for i := len(history) - 1; i >= 0; i-- {
		record := history[i]
		if record.RoundID == "" {
			continue
		}
		check, found := latest[record.AccountID]
		if !found {
			check = accountCheck{roundID: record.RoundID, at: record.Time, result: record.RoundResult}
			switch record.RoundResult {
			case "pass":
				check.state = accountNormal
			case "fail", "error":
				// A request error can trigger a failed round under the error policy.
				check.state, check.result = accountCheckError, "error"
			case "skipped":
				check.state = accountCheckSkipped
			default:
				continue
			}
		}
		if record.RoundID == check.roundID && record.RoundResult == "fail" && !record.Skipped && record.Error == "" && !record.Passed {
			check.state, check.result = accountDegraded, "fail"
		}
		if record.RoundID == check.roundID && record.RoundResult == "skipped" && check.state == accountCheckSkipped && check.reason == "" {
			check.reason = skippedCheckReason(record)
		}
		latest[record.AccountID] = check
	}
	return latest
}

func (p *Plugin) accountRowsLocked() []AccountRow {
	if p.accountRows == nil {
		return nil
	}
	latest := latestAccountChecks(p.state.History)
	rows := make([]AccountRow, len(p.accountRows))
	for i, row := range p.accountRows {
		if row.CanCheck {
			row.State = accountNormal
		}
		row.CheckState = accountUnchecked
		if check, found := latest[row.ID]; found {
			row.LastCheckedAt, row.LastResult = check.at, check.result
			row.CheckState, row.CheckReason = check.state, check.reason
		}
		row.StateLabel = accountStateLabel(row.State)
		row.CheckStateLabel = accountStateLabel(row.CheckState)
		rows[i] = row
	}
	return rows
}
