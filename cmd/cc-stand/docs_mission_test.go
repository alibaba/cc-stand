package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// 指南里教人用的 mission 命令，子命令和参数都得是命令行真有的。
func TestGuideMissionCommandsExist(t *testing.T) {
	t.Parallel()
	command := regexp.MustCompile("cc-stand mission ([a-z]+)([^`\n]*)")
	option := regexp.MustCompile(`--[a-z-]+`)
	var guides []string
	for _, dir := range []string{filepath.Join("docs", "user-guide"), filepath.Join("web", "scripts", "docs-en")} {
		found, err := filepath.Glob(filepath.Join("..", "..", dir, "*.md"))
		if err != nil {
			t.Fatal(err)
		}
		guides = append(guides, found...)
	}
	seen := 0
	for _, path := range guides {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, match := range command.FindAllStringSubmatch(string(data), -1) {
			seen++
			var usage []string
			for _, line := range strings.Split(missionUsage, "\n") {
				if strings.HasPrefix(line, "  "+match[1]+" ") {
					usage = append(usage, line)
				}
			}
			if len(usage) == 0 {
				t.Errorf("%s: mission has no command %q", filepath.Base(path), match[1])
				continue
			}
			for _, flag := range option.FindAllString(match[2], -1) {
				if !strings.Contains(strings.Join(usage, "\n"), flag) {
					t.Errorf("%s: mission %s has no %s", filepath.Base(path), match[1], flag)
				}
			}
		}
	}
	if seen < 10 {
		t.Fatalf("only %d mission commands found in the guide", seen)
	}
}

// 指南照着界面写：停住的原因和按钮在两边是同一套字，三件事分开定的那张表不能丢。
func TestLongRunningGuideMatchesConsole(t *testing.T) {
	t.Parallel()
	web := filepath.Join("..", "..", "web", "src")
	labels := []string{"已改派，等你确认", "Stand 提议结束", "很久没有进展", "天没有新记录"}
	requireFileText(t, filepath.Join(web, "lib", "mission.ts"), labels...)
	buttons := []string{"知道了", "不结束", "开长期跟进", "不再等", "长期跟进", "在等什么", "听谁的", "经过"}
	requireFileText(t, filepath.Join(web, "components", "missions", "mission-follow.tsx"), buttons...)
	requireUserGuideText(t, "long-running.md", append(append(labels, buttons...),
		"## 跟多久、谁来叫醒、发不发得出去",
		"**开了长期跟进，不等于 Stand 一直盯着群。**",
		"建议留在「请求批准」",
		"全部事项（含已结束）",
	)...)
	requireUserGuideText(t, "README.md", "(./long-running.md)")
	requireFileText(t, filepath.Join("..", "..", "web", "scripts", "docs-en", "long-running.md"),
		append(append(labels, buttons...), "**Long-term follow-up does not make the Stand watch the chat.**", "全部事项（含已结束）")...)
}
