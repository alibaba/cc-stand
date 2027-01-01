package pluginruntime

import (
	"context"
	"strings"
	"testing"
	"time"
)

type nothing struct{}

func (nothing) Check(context.Context, time.Time, []TriggerWatch) ([]TriggerHit, error) {
	return nil, nil
}

func TestRegisterChecksTheManifestAgainstTheCode(t *testing.T) {
	const manifest = "id: demo\ntriggers: [{id: due}]\nactions: [{id: add}]\n"
	action := Action{
		Prepare: func(map[string]any) (Prepared, error) { return Prepared{}, nil },
		Execute: func(context.Context, Env, Prepared) (any, error) { return nil, nil },
	}
	sources := func(ids ...string) func(EnvFunc) map[string]TriggerSource {
		return func(EnvFunc) map[string]TriggerSource {
			out := map[string]TriggerSource{}
			for _, id := range ids {
				out[id] = nothing{}
			}
			return out
		}
	}
	for name, tc := range map[string]struct {
		def  Definition
		want string // 空表示应当成功
	}{
		"complete":            {Definition{Manifest: []byte(manifest), Triggers: sources("due"), Actions: map[string]Action{"add": action}}, ""},
		"page only":           {Definition{Manifest: []byte("id: demo\n")}, ""},
		"missing trigger":     {Definition{Manifest: []byte(manifest), Actions: map[string]Action{"add": action}}, "triggers"},
		"undeclared trigger":  {Definition{Manifest: []byte(manifest), Triggers: sources("due", "late"), Actions: map[string]Action{"add": action}}, "triggers"},
		"missing action":      {Definition{Manifest: []byte(manifest), Triggers: sources("due")}, "actions"},
		"undeclared action":   {Definition{Manifest: []byte(manifest), Triggers: sources("due"), Actions: map[string]Action{"add": action, "drop": action}}, "actions"},
		"action without code": {Definition{Manifest: []byte(manifest), Triggers: sources("due"), Actions: map[string]Action{"add": {}}}, "incomplete"},
		"nil trigger source": {Definition{
			Manifest: []byte("id: demo\ntriggers: [{id: due}]\n"),
			Triggers: func(EnvFunc) map[string]TriggerSource { return map[string]TriggerSource{"due": nil} },
		}, "incomplete"},
		"nil query":            {Definition{Manifest: []byte("id: demo\n"), Queries: map[string]Query{"list": nil}}, "incomplete"},
		"manifest without id":  {Definition{Manifest: []byte("name: demo\n")}, "no id"},
		"manifest is not yaml": {Definition{Manifest: []byte("id: [")}, "manifest"},
	} {
		err := (&Registry{}).Register(tc.def)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: err = %v, want %q", name, err, tc.want)
		}
	}
}

func TestRegistryOrder(t *testing.T) {
	r := &Registry{}
	for _, d := range []Definition{{Manifest: []byte("id: c"), Order: 1}, {Manifest: []byte("id: b"), Order: 2}, {Manifest: []byte("id: a"), Order: 2}} {
		if err := r.Register(d); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.Register(Definition{Manifest: []byte("id: a")}); err == nil {
		t.Fatal("registered the same id twice")
	}
	var ids string
	for _, d := range r.List() {
		ids += d.ID()
	}
	if ids != "cab" {
		t.Fatalf("order = %s", ids)
	}
}
