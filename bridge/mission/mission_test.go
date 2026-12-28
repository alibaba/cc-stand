package mission

import (
	"errors"
	"testing"
)

func TestOwnerWriteNeedsOriginCCAndConfirmedStand(t *testing.T) {
	owned := Owner{CCID: "cc-a", OriginStand: "stand-a", Current: "stand-a"}
	reassigned := Owner{CCID: "cc-a", OriginStand: "stand-a", Current: "stand-b"}
	confirmed := Owner{CCID: "cc-a", OriginStand: "stand-a", LastConfirm: "stand-b", Current: "stand-b"}
	back := Owner{CCID: "cc-a", OriginStand: "stand-a", Current: "stand-a"}
	backAfterConfirm := Owner{CCID: "cc-a", OriginStand: "stand-a", LastConfirm: "stand-b", Current: "stand-a"}
	deleted := Owner{CCID: "cc-a", OriginStand: "stand-a"}
	for _, tc := range []struct {
		name      string
		owner     Owner
		cc, stand string
		state     State
		want      error
	}{
		{"旧事项不适用", Owner{}, "cc-b", "stand-b", StateNone, nil},
		{"来源 CC", owned, "cc-a", "stand-a", StateActive, nil},
		{"别的 CC", owned, "cc-b", "stand-a", StateActive, ErrCCRequired},
		{"不属于 CC 的轮次", owned, "", "", StateActive, ErrCCRequired},
		{"改派后的新 Stand", reassigned, "cc-a", "stand-b", StateUnconfirmed, ErrStandUnconfirmed},
		{"改派前就在跑的那一轮", reassigned, "cc-a", "stand-a", StateUnconfirmed, ErrStandUnconfirmed},
		{"确认之后的新 Stand", confirmed, "cc-a", "stand-b", StateActive, nil},
		{"确认之后旧 Stand 还在跑的那一轮", confirmed, "cc-a", "stand-a", StateActive, ErrStandUnconfirmed},
		{"没确认就换回来", back, "cc-a", "stand-a", StateActive, nil},
		{"确认过别的 Stand 再换回来", backAfterConfirm, "cc-a", "stand-a", StateUnconfirmed, ErrStandUnconfirmed},
		{"来源 CC 已删除", deleted, "cc-a", "stand-a", StateCCMissing, ErrCCRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.owner.State(); got != tc.state {
				t.Fatalf("state %q, want %q", got, tc.state)
			}
			if err := tc.owner.CheckWrite(tc.cc, tc.stand); !errors.Is(err, tc.want) {
				t.Fatalf("write %v, want %v", err, tc.want)
			}
		})
	}
	if owned.Check() != nil || confirmed.Check() != nil || (Owner{}).Check() != nil {
		t.Fatal("a confirmed owner must be allowed to continue")
	}
	if !errors.Is(reassigned.Check(), ErrStandUnconfirmed) || !errors.Is(deleted.Check(), ErrCCRequired) {
		t.Fatal("a reassigned or deleted owner must stop")
	}
}

func TestOwnerConfirmMustNameTheCurrentStand(t *testing.T) {
	reassigned := Owner{CCID: "cc-a", OriginStand: "stand-a", Current: "stand-b"}
	if err := reassigned.CheckConfirm("stand-b"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		owner Owner
		stand string
	}{
		{reassigned, "stand-a"}, {reassigned, "stand-c"}, {reassigned, ""},
		{Owner{CCID: "cc-a", OriginStand: "stand-a"}, ""}, {Owner{}, "stand-a"},
	} {
		if err := tc.owner.CheckConfirm(tc.stand); !errors.Is(err, ErrStandChanged) {
			t.Fatalf("%+v confirm %q: %v", tc.owner, tc.stand, err)
		}
	}
}

func TestReviseKeepsTheTextItOverwrites(t *testing.T) {
	next := func(s string) *string { return &s }
	got := Revise([]Part{
		{Name: "goal", Text: "旧目标", Next: next("新目标")},
		{Name: "context", Text: "背景"},
		{Name: "progress", Text: "第二版", Next: next("第三版"), Copied: true},
	}, Data{By: ByStand, StandID: "stand-a"})
	want := []Data{
		{By: ByBridge, Part: "goal", Text: "旧目标", Baseline: true},
		{By: ByStand, StandID: "stand-a", Part: "goal", Text: "新目标"},
		{By: ByStand, StandID: "stand-a", Part: "progress", Text: "第三版"},
	}
	if len(got) != len(want) {
		t.Fatalf("%d entries: %+v", len(got), got)
	}
	for i := range want {
		if got[i].Kind != KindFollowup || got[i].Data != want[i] {
			t.Fatalf("entry %d: %+v", i, got[i])
		}
	}
	if again := Revise([]Part{{Name: "goal", Text: "新目标", Next: next("新目标")}}, Data{}); len(again) != 0 {
		t.Fatalf("unchanged text was recorded: %+v", again)
	}
	if first := Revise([]Part{{Name: "progress", Next: next("第一版")}}, Data{By: ByOwner}); len(first) != 1 || first[0].Baseline {
		t.Fatalf("empty original must not leave a baseline: %+v", first)
	}
	if cleared := Revise([]Part{{Name: "progress", Text: "写着", Next: next("")}}, Data{By: ByOwner}); len(cleared) != 2 {
		t.Fatalf("clearing a part must keep what was there: %+v", cleared)
	}
}

func TestReplayComparesContent(t *testing.T) {
	first := Entry{EventID: "request:r1", Digest: "a"}
	if err := first.CheckReplay("a"); err != nil {
		t.Fatal(err)
	}
	if err := first.CheckReplay("b"); !errors.Is(err, ErrRequestConflict) {
		t.Fatal(err)
	}
}
