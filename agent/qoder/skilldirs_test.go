package qoder

import (
	"path/filepath"
	"testing"
)

func TestSkillDirs_UsesWorkDirAndHomeClaudeDir(t *testing.T) {
	tmp := t.TempDir()
	workDir := filepath.Join(tmp, "workspace")
	home := filepath.Join(tmp, "home")
	t.Setenv("HOME", home)

	a := &Agent{workDir: workDir}
	got := a.SkillDirs()

	if len(got) != 2 {
		t.Fatalf("len(SkillDirs()) = %d, want 2\n got=%v", len(got), got)
	}

	wantProject := filepath.Join(workDir, ".claude", "skills")
	if got[0] != wantProject {
		t.Errorf("SkillDirs()[0] = %q, want %q", got[0], wantProject)
	}

	wantHome := filepath.Join(home, ".claude", "skills")
	if got[1] != wantHome {
		t.Errorf("SkillDirs()[1] = %q, want %q", got[1], wantHome)
	}
}

func TestSkillDirs_FallsBackWhenHomeUnavailable(t *testing.T) {
	t.Setenv("HOME", "")

	a := &Agent{workDir: "/tmp/workspace"}
	got := a.SkillDirs()

	if len(got) < 1 {
		t.Fatal("expected at least one skill dir")
	}

	wantProject := "/tmp/workspace/.claude/skills"
	if got[0] != wantProject {
		t.Errorf("SkillDirs()[0] = %q, want %q", got[0], wantProject)
	}
}
