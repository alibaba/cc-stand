package bridge

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/dingconfig"
)

func cleanupPathStaging(t *testing.T, workDir string) []string {
	t.Helper()
	// Use the runtime writers so this regression follows the actual default
	// staging contract, rather than manufacturing paths only cleanup knows.
	paths := agentruntime.SaveFilesToDisk(workDir, []agentruntime.FileAttachment{{FileName: "sample.txt", Data: []byte("attachment")}})
	if len(paths) != 1 {
		t.Fatal("runtime did not stage attachment")
	}
	image, err := agentruntime.WriteWorkspaceImage(workDir, "sample.png", []byte("image"))
	if err != nil {
		t.Fatal(err)
	}
	return append(paths, image)
}

func cleanupPathAssertContents(t *testing.T, paths []string) {
	t.Helper()
	for i, path := range paths {
		want := []string{"attachment", "image"}[i%2]
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("preserved staging %s = %q, %v; want %q", path, data, err, want)
		}
	}
}

func cleanupPathRun(t *testing.T, f *cleanupFixture, categories ...string) {
	t.Helper()
	f.queue(categories...)
	// Explicitly confirm this synthetic shutdown even if queue already seals it.
	if err := f.store.finishSubscriptionCleanupShutdown(true, ""); err != nil {
		t.Fatal(err)
	}
	f.reopen(true)
}

func cleanupPathAssertWorkspaceRetained(t *testing.T, f *cleanupFixture, staging []string) {
	t.Helper()
	if data, err := os.ReadFile(filepath.Join(f.dir, "subscriptions", "target", "memory.md")); err != nil || string(data) != "target:memory.md" {
		t.Fatalf("shared memory changed: %q, %v", data, err)
	}
	cleanupPathAssertContents(t, staging)
	job := f.result()
	if job.Status != "partial" {
		t.Fatalf("unsafe workspace not reported as partial: %+v", job)
	}
	for _, result := range job.Results {
		if result.Status != "partial" || !strings.Contains(result.Message, "工作目录") || !strings.Contains(result.Message, "保留") {
			t.Fatalf("missing workspace retention warning: %+v", result)
		}
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupWorkspaceAliasesRetained(t *testing.T) {
	owners := []string{"other_proxy", "other_execution", "agent"}
	layouts := []string{"same", "ancestor", "descendant", "missing_descendant", "missing_after_ancestor", "relative_link"}
	for _, owner := range owners {
		for _, layout := range layouts {
			t.Run(owner+"/"+layout, func(t *testing.T) {
				f := newCleanupFixture(t)
				workspace := filepath.Join(f.dir, "subscriptions", "target")
				staging := cleanupPathStaging(t, workspace)
				otherStaging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target-other"))
				link := filepath.Join(f.dir, "workspace-alias")
				target, configured := workspace, link
				switch layout {
				case "ancestor":
					target = filepath.Dir(workspace)
				case "descendant":
					target = filepath.Join(workspace, "memory")
				case "missing_descendant":
					configured = filepath.Join(link, "not-created", "nested")
				case "missing_after_ancestor":
					target = filepath.Dir(workspace)
					configured = filepath.Join(link, "target", "not-created", "nested")
				case "relative_link":
					target = filepath.Join("subscriptions", "target")
				}
				if err := os.Symlink(target, link); err != nil {
					t.Fatal(err)
				}
				switch owner {
				case "other_proxy":
					f.cfg.Subscriptions[1].Proxy.WorkDir = configured
				case "other_execution":
					f.cfg.Subscriptions[1].Execution.WorkDir = configured
				case "agent":
					f.cfg.Agents = map[string]dingconfig.AgentConfig{"shared": {WorkDir: configured}}
				}
				cleanupPathRun(t, f, SubscriptionCleanupMemory, SubscriptionCleanupAttachments)
				cleanupPathAssertWorkspaceRetained(t, f, staging)
				cleanupPathAssertContents(t, otherStaging)
			})
		}
	}
}

func TestSubscriptionCleanupWorkspaceTargetPathAlias(t *testing.T) {
	f := newCleanupFixture(t)
	staging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target"))
	f.cfg.Subscriptions[1].Execution.WorkDir = filepath.Join(f.dir, "subscriptions", "target")
	alias := filepath.Join(t.TempDir(), "data-alias")
	if err := os.Symlink(f.dir, alias); err != nil {
		t.Fatal(err)
	}
	f.queue(SubscriptionCleanupMemory, SubscriptionCleanupAttachments)
	if err := f.store.finishSubscriptionCleanupShutdown(true, ""); err != nil {
		t.Fatal(err)
	}
	if err := f.store.Close(); err != nil {
		t.Fatal(err)
	}
	store, err := NewStoreWithSubscriptionCleanup(alias, f.cfg)
	if err != nil {
		t.Fatal(err)
	}
	f.store = store
	cleanupPathAssertWorkspaceRetained(t, f, staging)
}

func TestSubscriptionCleanupWorkspaceImplicitAlias(t *testing.T) {
	f := newCleanupFixture(t)
	staging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target"))
	f.cfg.Subscriptions = append(f.cfg.Subscriptions, dingconfig.SubscriptionConfig{ID: "implicit-alias"})
	if err := os.Symlink("target", filepath.Join(f.dir, "subscriptions", "implicit-alias")); err != nil {
		t.Fatal(err)
	}
	cleanupPathRun(t, f, SubscriptionCleanupMemory, SubscriptionCleanupAttachments)
	cleanupPathAssertWorkspaceRetained(t, f, staging)
}

func TestSubscriptionCleanupWorkspaceCaseAlias(t *testing.T) {
	for _, suffix := range []string{"TARGET", "TARGET/MEMORY", "TARGET/future/nested"} {
		t.Run(suffix, func(t *testing.T) {
			f := newCleanupFixture(t)
			workspace := filepath.Join(f.dir, "subscriptions", "target")
			info, err := os.Stat(filepath.Join(f.dir, "subscriptions", "TARGET"))
			if errors.Is(err, os.ErrNotExist) {
				t.Skip("case-sensitive filesystem")
			}
			if err != nil {
				t.Fatal(err)
			}
			original, err := os.Stat(workspace)
			if err != nil || !os.SameFile(info, original) {
				t.Fatalf("case alias does not match fixture: %v", err)
			}
			staging := cleanupPathStaging(t, workspace)
			f.cfg.Subscriptions[1].Execution.WorkDir = filepath.Join(f.dir, "subscriptions", suffix)
			cleanupPathRun(t, f, SubscriptionCleanupMemory, SubscriptionCleanupAttachments)
			cleanupPathAssertWorkspaceRetained(t, f, staging)
		})
	}
}

func TestSubscriptionCleanupWorkspaceUnknownPathRetained(t *testing.T) {
	for _, kind := range []string{"dangling_link", "symlink_loop", "symlink_parent", "not_directory", "invalid_path", "permission"} {
		t.Run(kind, func(t *testing.T) {
			f := newCleanupFixture(t)
			staging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target"))
			probe := filepath.Join(f.dir, "unknown-workspace")
			var configured string
			switch kind {
			case "dangling_link":
				if err := os.Symlink(filepath.Join(f.dir, "missing"), probe); err != nil {
					t.Fatal(err)
				}
				configured = filepath.Join(probe, "future", "nested")
			case "symlink_loop":
				if err := os.Symlink(probe, probe); err != nil {
					t.Fatal(err)
				}
				configured = filepath.Join(probe, "future")
			case "symlink_parent":
				if err := os.Symlink(filepath.Join(f.dir, "subscriptions", "target", "memory"), probe); err != nil {
					t.Fatal(err)
				}
				// Join would erase the parent traversal before filesystem resolution.
				configured = probe + string(filepath.Separator) + ".." + string(filepath.Separator) + "memory"
			case "not_directory":
				if err := os.WriteFile(probe, []byte("not a directory"), 0600); err != nil {
					t.Fatal(err)
				}
				configured = filepath.Join(probe, "future")
			case "invalid_path":
				configured = probe + "\x00"
			case "permission":
				// Create an empty, non-searchable fixture directory. No chmod or
				// permission changes to any existing path are needed, even at cleanup.
				if err := os.Mkdir(probe, 0600); err != nil {
					t.Fatal(err)
				}
				configured = filepath.Join(probe, "future", "nested")
				if _, err := os.Lstat(configured); !errors.Is(err, os.ErrPermission) {
					t.Skipf("filesystem does not enforce directory search permission: %v", err)
				}
			}
			f.cfg.Subscriptions[1].Execution.WorkDir = configured
			cleanupPathRun(t, f, SubscriptionCleanupMemory, SubscriptionCleanupAttachments)
			cleanupPathAssertWorkspaceRetained(t, f, staging)
		})
	}
}

func TestSubscriptionCleanupWorkspaceExclusiveMemory(t *testing.T) {
	f := newCleanupFixture(t)
	staging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target"))
	f.cfg.Subscriptions[1].Execution.WorkDir = filepath.Join(f.dir, "unrelated", "future", "nested")
	cleanupPathRun(t, f, SubscriptionCleanupMemory)
	for _, name := range []string{"memory", "memory.md", "profile.md", "style.md", "archive", "dreams"} {
		if f.exists(filepath.Join("subscriptions", "target", name)) {
			t.Fatalf("exclusive memory retained: %s", name)
		}
	}
	cleanupPathAssertContents(t, staging)
	if job := f.result(); job.Status != "completed" || job.Results[0].Status != "completed" {
		t.Fatalf("exclusive workspace cleanup did not complete: %+v", job)
	}
	if !f.exists("subscriptions/target/AGENTS.md") || !f.exists("subscriptions/target/custom/code.go") || !f.exists("attachments/dingtalkdws/target/photo.png") {
		t.Fatal("memory cleanup deleted unselected files")
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupStagingExclusiveWorkspace(t *testing.T) {
	f := newCleanupFixture(t)
	workspace := filepath.Join(f.dir, "subscriptions", "target")
	staging := cleanupPathStaging(t, workspace)
	otherStaging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target-other"))
	f.write("subscriptions/target/.cc-stand/unrelated.txt", []byte("keep"))
	f.write("execution-workspaces/shared/session/code.go", []byte("keep"))
	sharedStaging := cleanupPathStaging(t, filepath.Join(f.dir, "execution-workspaces", "shared", "session"))
	// Missing, unrelated configured paths must not disable default-dir cleanup.
	alias := filepath.Join(f.dir, "unrelated-alias")
	if err := os.Symlink(filepath.Join(f.dir, "execution-workspaces"), alias); err != nil {
		t.Fatal(err)
	}
	f.cfg.Subscriptions[1].Execution.WorkDir = filepath.Join(alias, "future", "nested")
	cleanupPathRun(t, f, SubscriptionCleanupAttachments)
	for _, path := range staging {
		if _, err := os.Lstat(filepath.Dir(path)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("exclusive staging directory retained: %s: %v", path, err)
		}
	}
	if f.exists("attachments/dingtalkdws/target/photo.png") {
		t.Fatal("platform attachment retained")
	}
	for _, name := range []string{"memory.md", "AGENTS.md", "tool-context.json", "custom/code.go", ".cc-stand/unrelated.txt"} {
		if !f.exists(filepath.Join("subscriptions", "target", name)) {
			t.Fatalf("attachment cleanup removed unselected file %s", name)
		}
	}
	if f.store.Item("target-item") == nil || f.store.Session("subscription:target:proxy") == "" || len(f.store.LoadMessages("target", 0, 0, 10)) != 1 || !f.store.SubscriptionCleanupCutoff("target").IsZero() {
		t.Fatal("attachment cleanup changed unselected records")
	}
	cleanupPathAssertContents(t, otherStaging)
	cleanupPathAssertContents(t, sharedStaging)
	if job := f.result(); job.Status != "partial" || !strings.Contains(job.Results[0].Message, "execution workspace") || !strings.Contains(job.Results[0].Message, "保留") {
		t.Fatalf("shared execution staging retention not reported: %+v", job)
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupStagingCustomWorkspacesRetained(t *testing.T) {
	f := newCleanupFixture(t)
	proxy, execution, agent := t.TempDir(), t.TempDir(), t.TempDir()
	f.cfg.Subscriptions[0].Proxy.WorkDir = proxy
	f.cfg.Subscriptions[0].Execution.WorkDir = execution
	f.cfg.Agents = map[string]dingconfig.AgentConfig{"execution": {WorkDir: agent}}
	var paths []string
	for _, workspace := range []string{proxy, execution, agent} {
		paths = append(paths, cleanupPathStaging(t, workspace)...)
	}
	cleanupPathRun(t, f, SubscriptionCleanupAttachments)
	cleanupPathAssertContents(t, paths)
	job := f.result()
	if job.Status != "partial" || !strings.Contains(job.Results[0].Message, "proxy workdir") || !strings.Contains(job.Results[0].Message, "execution workspace") {
		t.Fatalf("custom staging retention not reported: %+v", job)
	}
	f.assertOtherUnchanged()
}

func TestSubscriptionCleanupStagingUnsafePathRetained(t *testing.T) {
	for _, suffix := range []string{".cc-stand", ".cc-stand/images", ".cc-stand/attachments"} {
		t.Run(suffix, func(t *testing.T) {
			f := newCleanupFixture(t)
			workspace := filepath.Join(f.dir, "subscriptions", "target")
			cleanupPathStaging(t, workspace)
			otherStaging := cleanupPathStaging(t, filepath.Join(f.dir, "subscriptions", "target-other"))
			path := filepath.Join(workspace, suffix)
			if err := os.Rename(path, path+"-saved"); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Join(f.dir, "subscriptions", "target-other", suffix), path); err != nil {
				t.Fatal(err)
			}
			cleanupPathRun(t, f, SubscriptionCleanupAttachments)
			if info, err := os.Lstat(path); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Fatalf("unsafe staging alias changed: %v, %v", info, err)
			}
			cleanupPathAssertContents(t, otherStaging)
			if job := f.result(); job.Status != "partial" || !strings.Contains(job.Results[0].Message, "不安全路径") {
				t.Fatalf("unsafe staging path not reported: %+v", job)
			}
			f.assertOtherUnchanged()
		})
	}
}
