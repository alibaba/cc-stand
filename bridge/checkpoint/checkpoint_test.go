package checkpoint

import "testing"

// facts 是测试用的事实表；calls 记下判定实际取了哪些事实。
type facts struct {
	capability, identity        bool
	anyActive, standardActive   bool
	ownerCredential, sameOrigin bool
	localCaller                 bool
	turnVerified, turnGlobal    bool
	calls                       []string
}

func (f *facts) note(name string, v bool) bool { f.calls = append(f.calls, name); return v }

func (f *facts) TurnCapability() bool          { return f.note("capability", f.capability) }
func (f *facts) AgentIdentity() bool           { return f.note("identity", f.identity) }
func (f *facts) AnyAgentTurnActive() bool      { return f.note("anyActive", f.anyActive) }
func (f *facts) StandardAgentTurnActive() bool { return f.note("standardActive", f.standardActive) }
func (f *facts) OwnerCredential() bool         { return f.note("ownerCredential", f.ownerCredential) }
func (f *facts) SameOriginConsole() bool       { return f.note("sameOrigin", f.sameOrigin) }
func (f *facts) LocalCaller() bool             { return f.note("localCaller", f.localCaller) }
func (f *facts) TurnVerified() bool            { return f.note("turnVerified", f.turnVerified) }
func (f *facts) TurnGlobalAuthority() bool     { return f.note("turnGlobal", f.turnGlobal) }

func TestOwnerOnly(t *testing.T) {
	cases := []struct {
		name    string
		facts   facts
		allowed bool
		rule    string
	}{
		{"agent with capability", facts{capability: true, ownerCredential: true, sameOrigin: true}, false, "owner-only/agent-caller"},
		{"agent with identity only", facts{identity: true, sameOrigin: true}, false, "owner-only/agent-caller"},
		{"anonymous, nothing running", facts{}, true, "owner-only/no-active-agent"},
		{"anonymous while agent runs", facts{anyActive: true}, false, "owner-only/anonymous-while-agent-active"},
		{"owner credential while agent runs", facts{anyActive: true, ownerCredential: true}, true, "owner-only/owner-credential"},
		{"console while agent runs", facts{anyActive: true, sameOrigin: true}, true, "owner-only/same-origin-console"},
	}
	for _, c := range cases {
		f := c.facts
		d := CheckPolicy(OwnerOnly, &f)
		if d.Allowed != c.allowed || d.Rule != c.rule {
			t.Errorf("%s: decision = %+v, want allowed=%v rule=%s", c.name, d, c.allowed, c.rule)
		}
		if !d.Allowed && d.Reason == "" {
			t.Errorf("%s: a denial must say why", c.name)
		}
	}
}

func TestOwnerOrGlobalAgent(t *testing.T) {
	cases := []struct {
		name    string
		facts   facts
		allowed bool
		rule    string
	}{
		{"identity without capability", facts{identity: true, sameOrigin: true}, false, "owner-or-global/identity-without-capability"},
		{"anonymous, no standard agent running", facts{anyActive: true}, true, "owner-or-global/no-active-standard-agent"},
		{"anonymous while standard agent runs", facts{standardActive: true}, false, "owner-or-global/anonymous-while-agent-active"},
		{"owner credential while standard agent runs", facts{standardActive: true, ownerCredential: true}, true, "owner-or-global/owner-credential"},
		{"console while standard agent runs", facts{standardActive: true, sameOrigin: true}, true, "owner-or-global/same-origin-console"},
		{"capability that matches no turn", facts{capability: true, identity: true, turnGlobal: true}, false, "owner-or-global/unverified-turn"},
		{"standard agent turn", facts{capability: true, identity: true, turnVerified: true}, false, "owner-or-global/standard-agent"},
		{"global agent turn", facts{capability: true, identity: true, turnVerified: true, turnGlobal: true}, true, "owner-or-global/global-agent-turn"},
	}
	for _, c := range cases {
		f := c.facts
		d := CheckPolicy(OwnerOrGlobalAgent, &f)
		if d.Allowed != c.allowed || d.Rule != c.rule {
			t.Errorf("%s: decision = %+v, want allowed=%v rule=%s", c.name, d, c.allowed, c.rule)
		}
	}
}

// 授权和运行插件每次都要证明是本人；引入外部代码还要在本机操作，本机命令行可以匿名。
func TestPluginPolicies(t *testing.T) {
	cases := []struct {
		name    string
		policy  Policy
		facts   facts
		allowed bool
		rule    string
	}{
		{"verified: agent", OwnerVerified, facts{identity: true, sameOrigin: true}, false, "owner-verified/agent-caller"},
		{"verified: anonymous, nothing running", OwnerVerified, facts{localCaller: true}, false, "owner-verified/anonymous"},
		{"verified: credential", OwnerVerified, facts{ownerCredential: true}, true, "owner-verified/owner-credential"},
		{"verified: console", OwnerVerified, facts{sameOrigin: true}, true, "owner-verified/same-origin-console"},
		{"local: agent", OwnerLocal, facts{capability: true, localCaller: true}, false, "owner-only/agent-caller"},
		{"local: command line", OwnerLocal, facts{localCaller: true}, true, "owner-only/no-active-agent"},
		{"local: command line while agent runs", OwnerLocal, facts{anyActive: true, localCaller: true}, false, "owner-only/anonymous-while-agent-active"},
		{"local: remote or another page", OwnerLocal, facts{}, false, "owner-local/not-local"},
		{"local: remote console", OwnerLocal, facts{anyActive: true, sameOrigin: true}, false, "owner-local/not-local"},
		{"local: console", OwnerLocal, facts{anyActive: true, sameOrigin: true, localCaller: true}, true, "owner-only/same-origin-console"},
	}
	for _, c := range cases {
		f := c.facts
		d := CheckPolicy(c.policy, &f)
		if d.Allowed != c.allowed || d.Rule != c.rule || (!d.Allowed && d.Reason == "") {
			t.Errorf("%s: decision = %+v, want allowed=%v rule=%s", c.name, d, c.allowed, c.rule)
		}
	}
}

// 事实按需取：Agent 的请求在取到凭证这一步就拒绝，不去验本机 owner 凭据或同源。
func TestFactsAreReadLazily(t *testing.T) {
	f := facts{capability: true, ownerCredential: true, sameOrigin: true}
	CheckPolicy(OwnerOnly, &f)
	if len(f.calls) != 1 || f.calls[0] != "capability" {
		t.Fatalf("owner-only read %v", f.calls)
	}
	f = facts{}
	CheckPolicy(OwnerOrGlobalAgent, &f)
	for _, call := range f.calls {
		if call == "ownerCredential" || call == "sameOrigin" || call == "turnVerified" || call == "turnGlobal" {
			t.Fatalf("owner-or-global read %v with nothing running", f.calls)
		}
	}
}

func TestEveryOperationHasAPolicyAndUnknownOnesAreDenied(t *testing.T) {
	ops := Operations()
	if len(ops) == 0 {
		t.Fatal("no operations registered")
	}
	for _, op := range ops {
		policy, ok := PolicyOf(op)
		if !ok || policy < OwnerOnly || policy > OwnerLocal {
			t.Errorf("operation %s has policy %v ok=%v", op, policy, ok)
		}
	}
	d := Check("not.registered", &facts{})
	if d.Allowed || d.Rule != "unregistered-operation" {
		t.Fatalf("unregistered operation decision = %+v", d)
	}
	// 本人的对话输入不对 Agent 开放；规则与配置对带全局管理身份的 Agent 轮次开放。
	global := &facts{capability: true, identity: true, turnVerified: true, turnGlobal: true}
	if Check(OpStandChatSay, global).Allowed || Check(OpRoundReply, global).Allowed {
		t.Fatal("owner-only operations must stay closed to agent turns")
	}
	for _, op := range []Operation{
		OpPluginInstall, OpPluginWrite, OpPluginDelete,
		OpPluginTodoWrite, OpPluginCalendarWrite,
		OpPluginActionRun, OpPluginActionApprove,
	} {
		if Check(op, global).Allowed {
			t.Fatalf("plugin owner-only operation %s must stay closed to agent turns", op)
		}
		if Check(op, &facts{localCaller: true}).Allowed {
			t.Fatalf("plugin operation %s must not trust an anonymous request", op)
		}
	}
	for _, op := range []Operation{OpPluginImport, OpPluginSourceWrite} {
		if Check(op, global).Allowed || Check(op, &facts{sameOrigin: true}).Allowed {
			t.Fatalf("plugin operation %s must stay on this machine and closed to agent turns", op)
		}
	}
	global = &facts{capability: true, identity: true, turnVerified: true, turnGlobal: true}
	if !Check(OpCCWrite, global).Allowed || !Check(OpStandWrite, global).Allowed {
		t.Fatal("management operations must stay open to global agent turns")
	}
}

func TestActionAllowed(t *testing.T) {
	if !ActionAllowed(nil, "reply") {
		t.Fatal("no boundary means everything is allowed")
	}
	if ActionAllowed([]string{}, "reply") {
		t.Fatal("an empty boundary allows nothing")
	}
	if !ActionAllowed([]string{"react", "reply"}, "reply") || ActionAllowed([]string{"react"}, "reply") {
		t.Fatal("boundary membership is wrong")
	}
}
