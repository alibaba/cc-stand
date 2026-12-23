package checkpoint

import "testing"

func TestContinuationAuthority(t *testing.T) {
	for _, tc := range []struct {
		name    string
		facts   ContinuationFacts
		allowed bool
	}{
		{"unknown owner", ContinuationFacts{CanCoordinate: true}, false},
		{"local", ContinuationFacts{LocalEndpoints: true}, true},
		{"other conversation", ContinuationFacts{LocalEndpoints: true, CrossConversation: true}, false},
		{"authorized cross-conversation", ContinuationFacts{LocalEndpoints: true, CrossConversation: true, CanCoordinate: true}, true},
		{"forged reply", ContinuationFacts{LocalEndpoints: true, Reply: true, CanCoordinate: true}, false},
		{"scoped reply", ContinuationFacts{LocalEndpoints: true, Reply: true, ReplyBound: true, CrossConversation: true}, true},
		{"disabled wake", ContinuationFacts{LocalEndpoints: true, Wake: true}, false},
		{"wake", ContinuationFacts{LocalEndpoints: true, Wake: true, ScheduleEnabled: true}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			result := CheckContinuation(tc.facts)
			if result.Allowed != tc.allowed || result.Rule == "" || !tc.allowed && result.Reason == "" {
				t.Fatalf("decision = %+v", result)
			}
		})
	}
}
