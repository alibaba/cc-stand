package todos

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/plugins/runtime"
)

func TestSourceSkipsHistory(t *testing.T) {
	now := time.Now()
	task := func(id string, due time.Duration) platformapi.TodoTask {
		return platformapi.TodoTask{ID: id, Title: id, DueAt: now.Add(due).Format(time.RFC3339)}
	}
	done := task("done", 10*time.Minute)
	done.Done = true
	source := &triggerSource{list: func(context.Context) ([]platformapi.TodoTask, error) {
		return []platformapi.TodoTask{
			task("soon", 30*time.Minute), task("tomorrow", 24*time.Hour), done, {ID: "no-due", Title: "没有截止时间"},
			task("overdue", -time.Hour), task("before-cc", -20*time.Hour), task("too-old", -30*time.Hour),
		}, nil
	}}
	hits, err := source.Check(context.Background(), now, []pluginruntime.TriggerWatch{
		{CCID: "due", TriggerID: "due_soon", CreatedAt: now},
		{CCID: "late", TriggerID: "overdue", CreatedAt: now.Add(-10 * time.Hour)},
		{CCID: "old", TriggerID: "overdue", CreatedAt: now.Add(-72 * time.Hour)},
		{CCID: "grace", TriggerID: "overdue", CreatedAt: now.Add(-10 * time.Hour), Params: map[string]any{"grace_minutes": 120}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, h := range hits {
		got = append(got, h.CCID+"/"+h.EntityID)
	}
	slices.Sort(got)
	if want := []string{"due/soon", "late/overdue", "old/before-cc", "old/overdue"}; !slices.Equal(got, want) {
		t.Fatalf("hits = %v, want %v", got, want)
	}
}

// 平台报错时给用户看的说明不带原始错误，超时交给框架说明。
func TestSourceHidesTheRawError(t *testing.T) {
	source := &triggerSource{list: func(context.Context) ([]platformapi.TodoTask, error) { return nil, errors.New("token=secret") }}
	_, err := source.Check(context.Background(), time.Now(), nil)
	var public *pluginruntime.TriggerError
	if !errors.As(err, &public) || public.Message != "读取待办失败" {
		t.Fatalf("err = %v", err)
	}
	ctx, cancel := context.WithDeadline(context.Background(), time.Now())
	defer cancel()
	if _, err := source.Check(ctx, time.Now(), nil); !errors.Is(err, context.DeadlineExceeded) || errors.As(err, &public) {
		t.Fatalf("timeout = %v", err)
	}
}

type fakeTasks struct {
	platformapi.Tasks
	self    *platformapi.SelfInfo
	created *platformapi.TodoCreateInput
}

func (f fakeTasks) GetSelfProfile(context.Context, string) (*platformapi.SelfInfo, error) {
	return f.self, nil
}

func (f fakeTasks) CreateTodo(_ context.Context, _ string, in platformapi.TodoCreateInput) (platformapi.TodoTask, error) {
	*f.created = in
	return platformapi.TodoTask{ID: "t-1"}, nil
}

// 待办只能分给本人：框架不知道是谁就问平台，还不知道就不建。
func TestCreateAssignsTheOwner(t *testing.T) {
	prepared, err := prepareCreate(map[string]any{"title": "写周报"})
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		known    string
		platform *platformapi.SelfInfo
		want     string
	}{
		"known by the framework": {"u1", &platformapi.SelfInfo{UserID: "u2"}, "u1"},
		"asked from platform":    {"", &platformapi.SelfInfo{UserID: "u2"}, "u2"},
		"unknown":                {"", nil, ""},
	} {
		var created platformapi.TodoCreateInput
		_, err := executeCreate(context.Background(), pluginruntime.Env{SelfUserID: tc.known, Tasks: fakeTasks{self: tc.platform, created: &created}}, prepared)
		if tc.want == "" {
			if err == nil || created.Title != "" {
				t.Errorf("%s: created %+v, err %v", name, created, err)
			}
		} else if err != nil || !slices.Equal(created.ExecutorUserIDs, []string{tc.want}) {
			t.Errorf("%s: created %+v, err %v", name, created, err)
		}
	}
}
