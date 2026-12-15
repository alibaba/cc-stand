package dingconfig

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
)

func TestSubscriptionReactionEmojiRoundTrip(t *testing.T) {
	for _, emoji := range []string{"收到", ReactionEmojiRandom} {
		t.Run(emoji, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Subscriptions = []SubscriptionConfig{{
				ID:            "sub-reaction",
				Name:          "reaction",
				Platform:      "dingtalkdws",
				Source:        SourceConfig{Type: "group", Target: "cid-reaction"},
				SendPolicy:    SendPolicyApproval,
				ReactionEmoji: emoji,
			}}
			path := filepath.Join(t.TempDir(), "config.yaml")
			if err := Save(path, cfg); err != nil {
				t.Fatal(err)
			}
			reloaded, err := Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if got := reloaded.Subscriptions[0].ReactionEmoji; got != emoji {
				t.Fatalf("reaction_emoji = %q, want %q", got, emoji)
			}
		})
	}
}

func TestSubscriptionReactionScopeRoundTripAndDefault(t *testing.T) {
	cfg := DefaultConfig()
	cfg.Subscriptions = []SubscriptionConfig{{
		ID:            "sub-reaction-scope",
		Name:          "reaction scope",
		Platform:      "dingtalkdws",
		Source:        SourceConfig{Type: "group", Target: "cid-reaction"},
		SendPolicy:    SendPolicyApproval,
		ReactionEmoji: "收到",
		ReactionScope: ReactionScopeMentions,
	}}
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := Save(path, cfg); err != nil {
		t.Fatal(err)
	}
	reloaded, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := reloaded.Subscriptions[0].ReactionScope; got != ReactionScopeMentions {
		t.Fatalf("reaction_scope = %q, want %q", got, ReactionScopeMentions)
	}
	defaulted := DefaultConfig()
	defaulted.Subscriptions = []SubscriptionConfig{{
		ID:       "sub-default-reaction-scope",
		Source:   SourceConfig{Type: "group", Target: "cid-default-reaction"},
		Platform: "dingtalkdws",
	}}
	defaulted.ApplyDefaults()
	if got := defaulted.Subscriptions[0].ReactionScope; got != ReactionScopeTriggered {
		t.Fatalf("defaulted reaction_scope = %q, want %q", got, ReactionScopeTriggered)
	}
}

func TestSubscriptionReactionScopeJSONRoundTrip(t *testing.T) {
	for _, tc := range []struct {
		name  string
		scope string
		want  string
	}{
		{name: "mentions", scope: ReactionScopeMentions, want: ReactionScopeMentions},
		{name: "omitted defaults to triggered", want: ReactionScopeTriggered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := DefaultConfig()
			cfg.Subscriptions = []SubscriptionConfig{{
				ID:            "sub-reaction-scope-json",
				Name:          "reaction scope json",
				Platform:      "dingtalkdws",
				Source:        SourceConfig{Type: "group", Target: "cid-reaction-json"},
				SendPolicy:    SendPolicyApproval,
				ReactionEmoji: "收到",
				ReactionScope: tc.scope,
			}}
			data, err := json.Marshal(cfg)
			if err != nil {
				t.Fatal(err)
			}
			var reloaded Config
			if err := json.Unmarshal(data, &reloaded); err != nil {
				t.Fatal(err)
			}
			reloaded.ApplyDefaults()
			if got := reloaded.Subscriptions[0].ReactionScope; got != tc.want {
				t.Fatalf("JSON reaction_scope = %q, want %q", got, tc.want)
			}
		})
	}
}

func TestSubscriptionReactionEmojiValidation(t *testing.T) {
	base := SubscriptionConfig{
		ID:         "sub-reaction",
		Name:       "reaction",
		Platform:   "dingtalkdws",
		Source:     SourceConfig{Type: "group", Target: "cid-reaction"},
		SendPolicy: SendPolicyApproval,
	}
	for _, emoji := range []string{"", ReactionEmojiRandom, "赞", "OK"} {
		cfg := DefaultConfig()
		sub := base
		sub.ReactionEmoji = emoji
		cfg.Subscriptions = []SubscriptionConfig{sub}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() rejected reaction_emoji %q: %v", emoji, err)
		}
	}

	cfg := DefaultConfig()
	base.ReactionEmoji = "不存在的表情"
	cfg.Subscriptions = []SubscriptionConfig{base}
	err := cfg.Validate()
	if err == nil {
		t.Fatal("Validate() accepted unsupported reaction_emoji")
	}
	if !strings.Contains(err.Error(), "reaction_emoji") {
		t.Fatalf("validation error = %v, want reaction_emoji context", err)
	}
}

func TestSubscriptionReactionScopeValidation(t *testing.T) {
	base := SubscriptionConfig{
		ID:            "sub-reaction-scope",
		Name:          "reaction scope",
		Platform:      "dingtalkdws",
		Source:        SourceConfig{Type: "group", Target: "cid-reaction"},
		SendPolicy:    SendPolicyApproval,
		ReactionEmoji: "收到",
	}
	for _, scope := range []string{"", ReactionScopeTriggered, ReactionScopeMentions} {
		cfg := DefaultConfig()
		sub := base
		sub.ReactionScope = scope
		cfg.Subscriptions = []SubscriptionConfig{sub}
		if err := cfg.Validate(); err != nil {
			t.Fatalf("Validate() rejected reaction_scope %q: %v", scope, err)
		}
	}

	for name, mutate := range map[string]func(*SubscriptionConfig){
		"unknown": func(sub *SubscriptionConfig) { sub.ReactionScope = "everything" },
		"direct mentions": func(sub *SubscriptionConfig) {
			sub.Source = SourceConfig{Type: "user", Target: "user-reaction"}
			sub.ReactionScope = ReactionScopeMentions
		},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := DefaultConfig()
			sub := base
			mutate(&sub)
			cfg.Subscriptions = []SubscriptionConfig{sub}
			err := cfg.Validate()
			if err == nil || !strings.Contains(err.Error(), "reaction_scope") {
				t.Fatalf("Validate() error = %v, want reaction_scope error", err)
			}
		})
	}
}
