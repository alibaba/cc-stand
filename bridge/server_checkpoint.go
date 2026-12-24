package bridge

import (
	"net/http"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

// 管理接口的放行判定都在检查点（bridge/checkpoint）做：接口只报操作名，
// 这里把请求上的证据取出来交给检查点，不在各接口上自己判断调用方是谁。

// checkManagement 判定这个请求能不能做某个管理操作；不能时返回 403 和检查点给出的原因。
func (s *Server) checkManagement(r *http.Request, op checkpoint.Operation) error {
	return managementDecisionError(checkpoint.Check(op, requestFacts{server: s, request: r}))
}

func managementDecisionError(decision checkpoint.Decision) error {
	if decision.Allowed {
		return nil
	}
	return httpError{status: http.StatusForbidden, msg: decision.Reason}
}

// authorizeManualSubscriptionControl 按「只给本人」的策略判定；具体操作请用 checkManagement 报操作名。
func (s *Server) authorizeManualSubscriptionControl(r *http.Request) error {
	return managementDecisionError(checkpoint.CheckPolicy(checkpoint.OwnerOnly, requestFacts{server: s, request: r}))
}

// authorizeManualOrGlobalSubscriptionControl 按「本人，或带全局管理身份的 Agent 轮次」的策略判定；
// 具体操作请用 checkManagement 报操作名。
func (s *Server) authorizeManualOrGlobalSubscriptionControl(r *http.Request) error {
	return managementDecisionError(checkpoint.CheckPolicy(checkpoint.OwnerOrGlobalAgent, requestFacts{server: s, request: r}))
}

// checkListenRound 拦下多听轮次里不该用的命令：能用的按名单放行（见 mission_listen.go）。
func (s *Server) checkListenRound(r *http.Request) error {
	f := requestFacts{server: s, request: r}
	if s.engine == nil || !f.TurnCapability() || missionListenAllows(r.URL.Path) {
		return nil
	}
	turn, err := s.engine.ResolveProxyTurnContext(f.identity())
	if err != nil || turn.Capability != f.capability() {
		return nil // 不是当前轮次，由各接口按原来的规则拒绝
	}
	if err := s.engine.listenRefusal(turn.ItemID); err != nil {
		return httpError{status: http.StatusForbidden, msg: err.Error()}
	}
	return nil
}

func (s *Server) authorizeProactiveRequest(r *http.Request) error {
	return s.checkManagement(r, checkpoint.OpConversationProactive)
}

// requestFacts 从一个 HTTP 请求上取检查点要的事实。
type requestFacts struct {
	server  *Server
	request *http.Request
}

// requestIsOwner：这次请求能证明是本人发的——带本人令牌或来自同源控制台，且没有任何 Agent 身份。
func (s *Server) requestIsOwner(r *http.Request) bool {
	f := requestFacts{server: s, request: r}
	return !f.TurnCapability() && !f.AgentIdentity() && (f.OwnerCredential() || f.SameOriginConsole())
}

func (f requestFacts) capability() string {
	return strings.TrimSpace(f.request.Header.Get(ProxyTurnCapabilityHeader))
}

func (f requestFacts) identity() string {
	return strings.TrimSpace(f.request.Header.Get(ProxySubscriptionHeader))
}

func (f requestFacts) TurnCapability() bool { return f.capability() != "" }

func (f requestFacts) AgentIdentity() bool { return f.identity() != "" }

func (f requestFacts) AnyAgentTurnActive() bool {
	return len(f.server.engine.activeProxyItemIDs()) != 0
}

func (f requestFacts) StandardAgentTurnActive() bool {
	return f.server.hasActiveStandardProxyTurn()
}

func (f requestFacts) OwnerCredential() bool {
	if strings.TrimSpace(f.request.Header.Get(OwnerControlTokenHeader)) == "" {
		return false
	}
	return requireLocalOwnerControl(f.request, f.server.ownerControlToken) == nil
}

func (f requestFacts) SameOriginConsole() bool {
	return f.server.isSameOriginBrowserControl(f.request)
}

func (f requestFacts) TurnVerified() bool {
	return f.server.authorizeProxyTurnView(f.identity(), f.capability()) == nil
}

func (f requestFacts) TurnGlobalAuthority() bool {
	sourceID := f.identity()
	source, ok := f.server.engine.subscription(sourceID)
	return ok && source.IsGlobalAgent() && f.server.engine.proxyTurnHadGlobalAuthority(sourceID, f.capability())
}
