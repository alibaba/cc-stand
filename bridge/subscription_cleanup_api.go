package bridge

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

type subscriptionCleanupCategory struct {
	ID          string `json:"id"`
	Label       string `json:"label"`
	Description string `json:"description"`
}

var subscriptionCleanupCategories = []subscriptionCleanupCategory{
	{"messages", "聊天记录", "清理本地对话归档并保留同步进度和去重标记。清理前的历史消息不再导入，升级前备份单独保留。"},
	{"processing", "处理记录", "该订阅的处理轮次、草稿、执行结果、用量，以及它名下事项的经过；共享事项本身（连同抄下的发起人原话）和必要的投递安全证据保留。"},
	{"memory", "记忆", "该订阅的本地记忆、归档、Dream 和交接摘要；不修改订阅规则或自定义工作目录。"},
	{"attachments", "附件", "能确认属于该订阅的本地附件；共享文件与钉钉原始附件保留。"},
	{"agent_sessions", "Agent 会话", "解除该订阅的本地会话绑定；外部 Agent 自己保存的历史及共享 Execution 会话保留。"},
	{"backups", "备份", "清理可确认归属的备份数据，包括已校验的升级前消息文件。保留无法确认归属的文件。"},
}

type subscriptionCleanupPreview struct {
	SubscriptionID   string                        `json:"subscription_id"`
	PreviewToken     string                        `json:"preview_token"`
	Categories       []subscriptionCleanupCategory `json:"categories"`
	RequiresRestart  bool                          `json:"requires_restart"`
	RestartAvailable bool                          `json:"restart_available"`
	Warnings         []string                      `json:"warnings"`
	Blockers         []string                      `json:"blockers"`
	LatestJob        *SubscriptionCleanupJob       `json:"latest_job,omitempty"`
}

type subscriptionCleanupRequest struct {
	Categories   []string `json:"categories"`
	Confirmed    bool     `json:"confirmed"`
	AllowRestart bool     `json:"allow_restart"`
	PreviewToken string   `json:"preview_token"`
	RequestID    string   `json:"request_id"`
}

func (s *Server) SetSubscriptionCleanupRestart(restart func(bool)) {
	s.cleanupMu.Lock()
	defer s.cleanupMu.Unlock()
	s.cleanupRestart = restart
}

func (s *Server) AbortSubscriptionCleanup(reason string) error {
	return s.engine.store.finishSubscriptionCleanupShutdown(false, reason)
}

func (s *Server) ConfirmSubscriptionCleanupShutdown() error {
	if !s.engine.cleanupPending.Load() || s.cleanupCloseFailed.Load() || s.engine.cleanupUnsafeTeardown.Load() || s.engine.activeTurns.Load() != 0 {
		return errors.New("服务或 Agent 未完成安全关停")
	}
	s.engine.mu.Lock()
	active := len(s.engine.runtimes) != 0 || len(s.engine.executionProcesses) != 0
	s.engine.mu.Unlock()
	if active || len(agentruntime.DefaultLeakRegistry().Snapshot()) != 0 || len(LoadLeakedProcesses(s.engine.store.dataDir)) != 0 {
		return errors.New("仍有运行时或未确认退出的 Agent 进程")
	}
	return s.engine.store.finishSubscriptionCleanupShutdown(true, "")
}

func (s *Server) authorizeSubscriptionCleanup(r *http.Request) error {
	denied := httpError{status: http.StatusForbidden, msg: "清理记录仅允许本人通过本机同源控制台或本机 owner 凭据操作"}
	if r.Header.Get(ProxyTurnCapabilityHeader) != "" || r.Header.Get(ProxySubscriptionHeader) != "" || r.Header.Get(HistoryExecItemHeader) != "" || r.Header.Get(HistoryExecIDHeader) != "" || r.Header.Get(HistoryExecCapabilityHeader) != "" {
		return denied
	}
	if r.Header.Get(OwnerControlTokenHeader) != "" {
		return requireLocalOwnerControl(r, s.ownerControlToken)
	}
	remoteHost, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		remoteHost = r.RemoteAddr
	}
	if ip := net.ParseIP(strings.Trim(remoteHost, "[]")); ip == nil || !ip.IsLoopback() {
		return denied
	}
	host, _, err := net.SplitHostPort(r.Host)
	if err != nil {
		host = r.Host
	}
	if ip := net.ParseIP(strings.Trim(host, "[]")); !strings.EqualFold(host, "localhost") && (ip == nil || !ip.IsLoopback()) {
		return denied
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" {
		return denied
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		if r.Method == http.MethodGet && r.Header.Get("Sec-Fetch-Site") == "same-origin" {
			return nil
		}
		return denied
	}
	u, err := url.Parse(origin)
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	if err != nil || u.Scheme != scheme || !strings.EqualFold(u.Host, r.Host) || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" {
		return denied
	}
	return nil
}

func (s *Server) cleanupPreviewToken(sub dingconfig.SubscriptionConfig, expires string) string {
	mac := hmac.New(sha256.New, s.updateTokenKey)
	_, _ = mac.Write([]byte("subscription-cleanup-v1\x00" + expires + "\x00"))
	data, _ := json.Marshal(sub)
	_, _ = mac.Write(data)
	return expires + "." + hex.EncodeToString(mac.Sum(nil))
}

func (s *Server) validCleanupPreviewToken(sub dingconfig.SubscriptionConfig, token string) bool {
	expires, _, ok := strings.Cut(token, ".")
	if !ok {
		return false
	}
	deadline, err := strconv.ParseInt(expires, 10, 64)
	if err != nil || deadline < time.Now().Unix() || deadline > time.Now().Add(16*time.Minute).Unix() {
		return false
	}
	return hmac.Equal([]byte(token), []byte(s.cleanupPreviewToken(sub, expires)))
}

const cleanupUnsafeTeardownBlocker = "本次运行中 Agent 关停曾失败或超时，无法确认旧进程已退出；请检查诊断并重启服务后再清理。"

func (s *Server) cleanupBlockers(subID string) []string {
	blockers := s.engine.store.SubscriptionCleanupBlockers(subID)
	if s.engine.cleanupUnsafeTeardown.Load() {
		blockers = append(blockers, cleanupUnsafeTeardownBlocker)
	}
	if s.engine.activeTurns.Load() != 0 || len(s.engine.dreamAgentGate) != 0 {
		blockers = append(blockers, "有 Agent 或记忆整理任务正在运行，请等待任务结束后重试。")
	}
	s.engine.mu.Lock()
	if len(s.engine.executionProcesses) != 0 {
		blockers = append(blockers, "有外部执行任务尚未结束，请先结束执行任务。")
	}
	s.engine.mu.Unlock()
	if len(agentruntime.DefaultLeakRegistry().Snapshot()) != 0 || len(LoadLeakedProcesses(s.configSnapshot().Runtime.DataDir)) != 0 {
		blockers = append(blockers, "存在尚未确认退出的 Agent 进程，请先处理诊断中的泄漏进程。")
	}
	if blockers == nil {
		blockers = []string{}
	}
	return blockers
}

func (s *Server) handleSubscriptionCleanup(w http.ResponseWriter, r *http.Request, subID, jobID string) (any, error) {
	if err := s.authorizeSubscriptionCleanup(r); err != nil {
		return nil, err
	}
	if jobID != "" {
		if r.Method != http.MethodGet {
			return nil, methodNotAllowed()
		}
		if !validCleanupRequestID(jobID) {
			return nil, httpError{status: http.StatusBadRequest, msg: "无效的清理任务编号"}
		}
		job, err := s.engine.store.SubscriptionCleanupJob(subID, jobID)
		if err != nil {
			return nil, err
		}
		if job == nil {
			return nil, httpError{status: http.StatusNotFound, msg: "清理任务不存在"}
		}
		return job, nil
	}
	sub, ok := s.engine.subscription(subID)
	if !ok {
		return nil, httpError{status: http.StatusNotFound, msg: "订阅不存在"}
	}
	switch r.Method {
	case http.MethodGet:
		job, err := s.engine.store.SubscriptionCleanupJob(subID, "")
		if err != nil {
			return nil, err
		}
		s.cleanupMu.Lock()
		available := s.cleanupRestart != nil
		s.cleanupMu.Unlock()
		return subscriptionCleanupPreview{
			SubscriptionID:   subID,
			PreviewToken:     s.cleanupPreviewToken(sub, strconv.FormatInt(time.Now().Add(15*time.Minute).Unix(), 10)),
			Categories:       subscriptionCleanupCategories,
			RequiresRestart:  true,
			RestartAvailable: available,
			Warnings: []string{
				"清理不可撤销，不会新建含历史内容的备份。订阅配置、钉钉原始记录和 DWS 登录凭据不会删除。",
				"只清理所选类别；未勾选的记忆、处理记录或 Agent 历史可能仍包含聊天内容。",
				"共享事项、跨订阅引用、全局日志、富媒体共享缓存、外部 Agent 历史及无法确认归属的文件会保留；全选也不代表安全擦除所有副本。",
				"清理聊天或处理记录后，清理水位之前的历史与迟到消息不再导入；新的消息仍按原订阅规则接收。",
			},
			Blockers:  s.cleanupBlockers(subID),
			LatestJob: job,
		}, nil
	case http.MethodPost:
		var body subscriptionCleanupRequest
		r.Body = http.MaxBytesReader(w, r.Body, 8192)
		if err := decodeStrictInternalJSON(r, &body); err != nil {
			return nil, httpError{status: http.StatusBadRequest, msg: "无效的清理请求"}
		}
		if !body.Confirmed || !body.AllowRestart || !validCleanupRequestID(body.RequestID) || !validCleanupCategories(body.Categories) {
			return nil, httpError{status: http.StatusBadRequest, msg: "请选择清理类别，并明确确认清理和服务重启"}
		}
		slices.Sort(body.Categories)
		s.cleanupMu.Lock()
		defer s.cleanupMu.Unlock()
		previous, err := s.engine.store.SubscriptionCleanupJob(subID, body.RequestID)
		if err != nil {
			return nil, err
		}
		if previous != nil {
			categories := slices.Clone(previous.Categories)
			slices.Sort(categories)
			if !slices.Equal(categories, body.Categories) || previous.SourceFingerprint != SubscriptionCleanupSourceFingerprint(sub) {
				return nil, httpError{status: http.StatusConflict, msg: "同一请求编号不能用于不同清理范围"}
			}
			return previous, nil
		}
		if !s.validCleanupPreviewToken(sub, body.PreviewToken) {
			message := "预检已过期或订阅配置已变化，请重新打开清理弹窗"
			return nil, httpError{status: http.StatusConflict, msg: message, body: map[string]string{
				"error": message, "code": "cleanup_preview_expired",
			}}
		}
		if s.cleanupRestart == nil {
			return nil, httpError{status: http.StatusConflict, msg: "当前运行方式不支持安全自动重启，未执行清理"}
		}
		if s.engine.cleanupPending.Load() {
			return nil, httpError{status: http.StatusConflict, msg: "已有清理任务等待重启，请勿重复提交"}
		}
		s.versionUpdateMu.Lock()
		defer s.versionUpdateMu.Unlock()
		if s.versionUpdating {
			return nil, httpError{status: http.StatusConflict, msg: "版本更新正在进行，请完成更新后再清理"}
		}
		if !s.engine.executionProgressMu.TryLock() {
			return nil, httpError{status: http.StatusConflict, msg: "外部执行状态正在变化，请稍后重试"}
		}
		defer s.engine.executionProgressMu.Unlock()
		if blockers := s.cleanupBlockers(subID); len(blockers) != 0 {
			return nil, httpError{status: http.StatusConflict, msg: strings.Join(blockers, " ")}
		}
		if !s.engine.runtimeLifecycleMu.TryLock() {
			return nil, httpError{status: http.StatusConflict, msg: "Agent 生命周期正在变化，请稍后重试"}
		}
		defer s.engine.runtimeLifecycleMu.Unlock()
		// A reset may have failed between the initial check and acquiring the lifecycle barrier.
		if s.engine.cleanupUnsafeTeardown.Load() {
			return nil, httpError{status: http.StatusConflict, msg: cleanupUnsafeTeardownBlocker}
		}
		select {
		case s.engine.dreamAgentGate <- struct{}{}:
		default:
			return nil, httpError{status: http.StatusConflict, msg: "记忆整理任务正在运行，请稍后重试"}
		}
		queued := false
		defer func() {
			if !queued {
				<-s.engine.dreamAgentGate
			}
		}()
		if s.engine.activeTurns.Load() != 0 {
			return nil, httpError{status: http.StatusConflict, msg: "Agent 已开始处理，请等待当前任务结束"}
		}
		now := time.Now().UTC()
		job, err := s.engine.store.QueueSubscriptionCleanup(SubscriptionCleanupJob{
			ID: body.RequestID, RequestID: body.RequestID, SubscriptionID: subID,
			Categories: body.Categories, Status: "queued", RequiresRestart: true,
			SourceFingerprint: SubscriptionCleanupSourceFingerprint(sub), CreatedAt: now, Cutoff: now,
		})
		if err != nil {
			return nil, httpError{status: http.StatusConflict, msg: "无法登记清理任务，请刷新预检并检查本地存储状态"}
		}
		s.engine.cleanupPending.Store(true)
		s.versionUpdating = true
		queued = true
		s.daemonMu.Lock()
		resumeDaemon := s.daemonRunning
		s.daemonMu.Unlock()
		restart := s.cleanupRestart
		time.AfterFunc(250*time.Millisecond, func() { restart(resumeDaemon) })
		w.WriteHeader(http.StatusAccepted)
		return job, nil
	default:
		return nil, methodNotAllowed()
	}
}

func validCleanupRequestID(id string) bool {
	if len(id) < 8 || len(id) > 80 {
		return false
	}
	for _, c := range id {
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '-' || c == '_') {
			return false
		}
	}
	return true
}

func validCleanupCategories(categories []string) bool {
	if len(categories) == 0 || len(categories) > len(subscriptionCleanupCategories) {
		return false
	}
	seen := make(map[string]bool, len(categories))
	for _, category := range categories {
		if seen[category] || !slices.ContainsFunc(subscriptionCleanupCategories, func(c subscriptionCleanupCategory) bool { return c.ID == category }) {
			return false
		}
		seen[category] = true
	}
	return true
}

func cleanupRequestAllowedWhileRestarting(r *http.Request) bool {
	if strings.HasPrefix(r.URL.Path, "/api/subscriptions/") {
		_, rest := splitAPIPath(r.URL.Path, "/api/subscriptions/")
		if rest == "cleanup" {
			return r.Method == http.MethodGet || r.Method == http.MethodPost
		}
		if strings.HasPrefix(rest, "cleanup/") {
			return r.Method == http.MethodGet
		}
	}
	if r.Method != http.MethodGet {
		return false
	}
	if r.URL.Path == "/healthz" || r.URL.Path == "/api/health" || r.URL.Path == "/api/status" {
		return true
	}
	return !strings.HasPrefix(r.URL.Path, "/api/") && !strings.HasPrefix(r.URL.Path, "/a2a") && !strings.HasPrefix(r.URL.Path, "/.well-known/")
}
