package dingtalkdws

import (
	"context"
	"errors"
	"strings"
)

type recallRejectedError struct{ message string }

func (e *recallRejectedError) Error() string      { return e.message }
func (*recallRejectedError) OutcomeUnknown() bool { return false }

// Protocol text and repeated-recall semantics are DWS-specific. Never expose
// raw diagnostics through the common platform API or its persisted audit.
func normalizeRecallError(err error) error {
	if err == nil {
		return nil
	}
	original := err.Error()
	lower := strings.ToLower(original)
	if strings.Contains(lower, "already recalled") || strings.Contains(original, "已撤回") {
		return nil
	}
	if isDefiniteRecallFailure(lower, original) {
		return &recallRejectedError{message: "DWS recall was rejected"}
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return context.DeadlineExceeded
	}
	if errors.Is(err, context.Canceled) {
		return context.Canceled
	}
	return errors.New("DWS recall result is unknown; verify in DingTalk")
}

func isDefiniteRecallFailure(lower, original string) bool {
	for _, marker := range []string{"forbidden", "permission denied", "not found", "expired", "invalid argument"} {
		if strings.Contains(lower, marker) {
			return true
		}
	}
	for _, marker := range []string{"无权限", "不存在", "已过期", "超过撤回", "不能撤回", "无法撤回", "参数错误"} {
		if strings.Contains(original, marker) {
			return true
		}
	}
	return false
}
