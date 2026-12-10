package dingconfig

import "testing"

// TestShouldSkipPreRoundOwnerRepliedTruthTable pins the inheritance rule for the
// two independent owner-reply gates.
//
// The pre-round gate (drop the round before the agent starts, saving a session)
// and the send-time gate (do not double-reply after a human took over) used to
// share one switch, so the only way to stop the pre-round gate from silently
// disabling a same-account multi-instance deployment was to also give up the
// anti-double-reply net. nil must therefore inherit, and an explicit value must
// decouple — in both directions.
func TestShouldSkipPreRoundOwnerRepliedTruthTable(t *testing.T) {
	on, off := true, false
	cases := []struct {
		name       string
		sendTime   *bool
		preRound   *bool
		wantSend   bool
		wantPreRun bool
	}{
		{"both unset default to on", nil, nil, true, true},
		{"pre-round inherits an explicit send-time false", &off, nil, false, false},
		{"pre-round inherits an explicit send-time true", &on, nil, true, true},
		{"explicit pre-round true overrides an inherited false", &off, &on, false, true},
		{"explicit pre-round false overrides an inherited true", &on, &off, true, false},
		{"both explicitly off", &off, &off, false, false},
		{"send-time unset, pre-round explicitly off", nil, &off, true, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sub := SubscriptionConfig{
				SkipIfOwnerReplied:         tc.sendTime,
				SkipPreRoundIfOwnerReplied: tc.preRound,
			}
			if got := sub.ShouldSkipOwnerReplied(); got != tc.wantSend {
				t.Errorf("ShouldSkipOwnerReplied() = %v, want %v", got, tc.wantSend)
			}
			if got := sub.ShouldSkipPreRoundOwnerReplied(); got != tc.wantPreRun {
				t.Errorf("ShouldSkipPreRoundOwnerReplied() = %v, want %v", got, tc.wantPreRun)
			}
		})
	}
}

// TestEffectiveTriggerScopeDelegatesToValidTriggerScope keeps a single source of
// truth for the legal trigger_scope set: EffectiveTriggerScope must not carry a
// second copy of the case list, because a value accepted in one place and
// silently defaulted in the other is exactly the shipped-documentation bug that
// Config.Lint now warns about.
func TestEffectiveTriggerScopeDelegatesToValidTriggerScope(t *testing.T) {
	for _, scope := range []string{TriggerScopeAll, TriggerScopeOthers, TriggerScopeMe, TriggerScopeNone} {
		if got := (SubscriptionConfig{TriggerScope: scope}).EffectiveTriggerScope(); got != scope {
			t.Errorf("EffectiveTriggerScope(%q) = %q, want it passed through", scope, got)
		}
	}
	// Unset and unknown both take the documented default.
	for _, scope := range []string{"", "keywords", "ALL", "none "} {
		if got := (SubscriptionConfig{TriggerScope: scope}).EffectiveTriggerScope(); got != TriggerScopeOthers {
			t.Errorf("EffectiveTriggerScope(%q) = %q, want the default %q", scope, got, TriggerScopeOthers)
		}
	}
}
