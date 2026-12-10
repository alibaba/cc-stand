package qoder

import (
	"context"
	"testing"
)

func TestAvailableModels_ReturnsExpectedOptions(t *testing.T) {
	a := &Agent{}
	models := a.AvailableModels(context.Background())

	if len(models) != 5 {
		t.Fatalf("len(AvailableModels()) = %d, want 5", len(models))
	}

	wantFirst := "auto"
	if models[0].Name != wantFirst {
		t.Errorf("AvailableModels()[0].Name = %q, want %q", models[0].Name, wantFirst)
	}

	wantLast := "lite"
	if models[len(models)-1].Name != wantLast {
		t.Errorf("AvailableModels()[last].Name = %q, want %q", models[len(models)-1].Name, wantLast)
	}
}

func TestAvailableModels_AllHaveDescriptions(t *testing.T) {
	a := &Agent{}
	models := a.AvailableModels(context.Background())

	for _, m := range models {
		if m.Desc == "" {
			t.Errorf("model %q has empty Desc", m.Name)
		}
	}
}
