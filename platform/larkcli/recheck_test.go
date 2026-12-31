package larkcli

import (
	"slices"
	"testing"
)

func TestOvertakingConversations(t *testing.T) {
	before := []string{"a", "b", "c", "d"}
	for _, tc := range []struct{ now, want []string }{
		{[]string{"a", "b", "c", "d"}, []string{"a"}},
		{[]string{"c", "a", "b", "d"}, []string{"c"}},
		{[]string{"d", "b", "a", "c"}, []string{"d", "b"}},
		{[]string{"new", "a", "b", "c"}, []string{"new"}},
		{[]string{"a", "c", "d"}, []string{"a"}},
		{[]string{"a", "b", "c", "d", "older"}, []string{"a"}},
	} {
		if got := overtaking(before, tc.now); !slices.Equal(got, tc.want) {
			t.Fatal(tc.now, got, tc.want)
		}
	}
	if overtaking(nil, before) != nil {
		t.Fatal("the first page is a baseline")
	}
}
