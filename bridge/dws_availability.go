package bridge

import (
	"context"
	"errors"
	"net"
	"strings"

	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func classifyDWSAvailabilityError(err error) *DWSAvailabilityIssue {
	if err == nil {
		return nil
	}
	var invalidID *dingtalkdws.InvalidDirectOpenIDError
	if errors.As(err, &invalidID) {
		return &DWSAvailabilityIssue{Kind: "invalid_source", Message: invalidID.Error(),
			Hint: "单聊身份标识不兼容，请补全同组织 userId 或重新选择联系人。"}
	}
	var authErr *dingtalkdws.AuthorizationError
	if errors.As(err, &authErr) {
		issue := &DWSAvailabilityIssue{
			Kind:    "authorization_required",
			Message: authErr.Error(),
			Hint:    "请打开全局设置「DWS 可用性」，查看 scope、产品、风险等级和授权类型后确认授权。",
			Action:  "open_dws_authorization",
		}
		switch authErr.Code {
		case "PAT_ORG_POLICY_DENIED":
			issue.Kind = "org_policy_denied"
			issue.Hint = "组织策略禁止该能力，请联系管理员检查 DWS/PAT 策略。"
			issue.Action = "contact_org_admin"
		case "PAT_SCOPE_AUTH_REQUIRED":
			issue.Kind = "application_permission_required"
			issue.Hint = "DWS 应用权限不足，请按提示重新登录并补充 scope。"
			issue.Action = "dws auth login"
		case "AGENT_CODE_NOT_EXISTS":
			issue.Kind = "agent_code_not_exists"
			issue.Hint = "请检查 DINGTALK_DWS_AGENTCODE 对应的应用注册。"
			issue.Action = "check_agent_code"
		}
		return issue
	}
	msg := err.Error()
	lower := strings.ToLower(msg)
	// CLI arguments (notably --timeout) are not timeout evidence.
	diagnostic := lower
	if _, detail, ok := strings.Cut(lower, " failed: "); ok {
		diagnostic = detail
	}
	var networkErr net.Error
	isTimeout := errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkErr) && networkErr.Timeout())
	issue := &DWSAvailabilityIssue{
		Kind:    "error",
		Message: msg,
		Hint:    "DWS 调用失败，请查看日志或重试。",
	}
	switch {
	case strings.Contains(lower, "not_authenticated") ||
		strings.Contains(msg, "未登录") ||
		strings.Contains(msg, "dws auth login"):
		issue.Kind = "not_authenticated"
		issue.Hint = "DWS 登录态不可用，请重新登录。"
		issue.Action = "dws auth login"
	case strings.Contains(msg, "TOKEN_VERIFIED_FAILED") ||
		strings.Contains(msg, "CLI 数据访问权限") ||
		strings.Contains(msg, "Token验证失败"):
		issue.Kind = "permission_denied"
		issue.Hint = "当前组织未开启或未授权 CLI 数据访问，消息读取不可用。"
	case strings.Contains(lower, "forbidden request"):
		issue.Kind = "forbidden"
		issue.Hint = "DWS 拒绝读取该会话，可能是权限或会话范围限制。"
	case strings.Contains(msg, "peerUid is required"):
		issue.Kind = "invalid_source"
		issue.Hint = "订阅的单聊标识不完整或不被当前 DWS 命令接受，请重新搜索并创建订阅。"
	case strings.Contains(lower, "chat message list") &&
		(strings.Contains(lower, "unknown command") ||
			strings.Contains(lower, "unknown flag") ||
			strings.Contains(msg, "chat.message:list")):
		issue.Kind = "old_dws"
		issue.Hint = "当前 DWS CLI 版本过旧，无法读取消息。请通过 npx 启动 cc-stand 自动修复，或运行 DWS 官方安装脚本升级到最新版本。"
		issue.Action = "upgrade dws"
	case isTimeout || strings.Contains(diagnostic, "timeout") || strings.Contains(diagnostic, "context deadline exceeded"):
		issue.Kind = "timeout"
		issue.Hint = "DWS 网关请求超时，可能是网络或服务临时不可用。"
	}
	return issue
}
