package bridge

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// PluginScaffoldOptions 控制 `cc-stand plugin init` 生成可发布插件脚手架的参数。
type PluginScaffoldOptions struct {
	ParentDir string
	ID        string
	Name      string
	Author    string
	Category  string
	Summary   string
	WithPage  bool
}

// PluginScaffoldResult 返回生成的插件目录及静态校验报告。
type PluginScaffoldResult struct {
	ID      string            `json:"id"`
	Dir     string            `json:"dir"`
	Files   []string          `json:"files"`
	Check   PluginCheckReport `json:"check"`
	Publish PluginCheckReport `json:"publish_check"`
}

// InitPluginScaffold 在目标父目录下生成一套符合 cc-stand.plugin/v1 规范的插件脚手架，
// 包含 plugin.yaml、RECIPE.md、示例 CLI 动作脚本及可选的沙箱 HTML 页面，开箱即通过静态校验。
func InitPluginScaffold(opts PluginScaffoldOptions) (PluginScaffoldResult, error) {
	id := strings.TrimSpace(opts.ID)
	if !pluginIDPattern.MatchString(id) {
		return PluginScaffoldResult{}, fmt.Errorf("%w: 插件 id %q 非法（仅允许小写字母、数字和连字符，1~32 字符）", ErrPluginInvalid, id)
	}
	if id == "todos" || id == "calendar" {
		return PluginScaffoldResult{}, fmt.Errorf("%w: %q 为官方内置插件保留 ID，请换一个名称", ErrPluginInvalid, id)
	}
	parent := strings.TrimSpace(opts.ParentDir)
	if parent == "" {
		cwd, err := os.Getwd()
		if err != nil {
			return PluginScaffoldResult{}, fmt.Errorf("resolve working directory: %w", err)
		}
		parent = cwd
	}
	targetDir := filepath.Join(parent, id)
	if _, err := os.Stat(targetDir); err == nil {
		return PluginScaffoldResult{}, fmt.Errorf("%w: 目标目录 %s 已存在", ErrPluginInvalid, targetDir)
	}

	name := strings.TrimSpace(opts.Name)
	if name == "" {
		name = id
	}
	author := strings.TrimSpace(opts.Author)
	if author == "" {
		author = "your-github-name"
	}
	category := strings.TrimSpace(opts.Category)
	if category == "" {
		category = "工具扩展"
	}
	summary := strings.TrimSpace(opts.Summary)
	if summary == "" {
		summary = fmt.Sprintf("%s 插件：通过 CLI 动作扩展 Stand 工作台能力。", name)
	}

	pageYAML := ""
	if opts.WithPage {
		pageYAML = fmt.Sprintf(`
page:
  kind: html
  entry: ui/index.html
  nav_label: %s
`, name)
	}

	manifestYAML := fmt.Sprintf(`api_version: cc-stand.plugin/v1
id: %s
name: %s
version: 0.1.0
category: %s
summary: %s
author: %s
source: 本地脚本
tags: [示例, 工具]

runtime:
  kind: cli
  timeout_sec: 15

permissions:
  - id: %s.read
    label: 读取 %s 插件数据
    risk: read
  - id: %s.write
    label: 在插件独立数据目录写入本地记录
    risk: local_write

actions:
  - id: ping
    name: 检查状态
    description: 返回插件运行状态与独立数据目录路径
    requires_permission: %s.read
    visibility: [model, app]
    side_effect: read
    command: [node, ./scripts/action.mjs, ping]
  - id: save_note
    name: 保存本地记录
    description: 将一条文本记录写入插件独立数据目录
    requires_permission: %s.write
    visibility: [model, app]
    side_effect: local_write
    command: [node, ./scripts/action.mjs, save_note]
    params:
      - name: text
        label: 记录内容
        type: string
        required: true
%s`, id, name, category, summary, author, id, name, id, id, id, pageYAML)

	recipeMD := fmt.Sprintf(`# %s

%s

## 能力与权限说明

- 仅读取与写入插件独立持久化目录（由宿主通过 `+"`CC_STAND_PLUGIN_DATA_DIR`"+` 注入），不触碰 cc-stand 主库 `+"`state.db`"+`。
- 不访问外网，不包含外发写操作。
- 依赖本机已安装 Node.js（用于执行 `+"`scripts/action.mjs`"+`）。

## 本地校验与发布步骤

1. 本地校验（含发布前检查）：
   `+"```bash"+`
   cc-stand plugin check ./%s --publish
   `+"```"+`
2. 推送到公开 GitHub 仓库，并在仓库 About 中添加 Topic：`+"`cc-stand-plugin`"+`。
3. 定时索引会自动扫描包含合法 `+"`plugin.yaml`"+` 的仓库，按 Star 与最近更新收录到 cc-stand 插件页「发现」列表；用户也可以直接输入 `+"`github:<owner>/<repo>`"+` 立即导入。
`, name, summary, id)

	actionScript := `#!/usr/bin/env node
import fs from "node:fs"
import path from "node:path"

const chunks = []
for await (const c of process.stdin) chunks.push(c)
const raw = Buffer.concat(chunks).toString("utf8").trim()
const input = raw ? JSON.parse(raw) : {}
const mode = process.argv[2] || input.action_id || "ping"
const dataDir = process.env.CC_STAND_PLUGIN_DATA_DIR || ""

if (mode === "save_note") {
  const text = String(input?.params?.text || "").trim()
  if (!text) {
    process.stderr.write("params.text is required\n")
    process.exit(1)
  }
  if (!dataDir) {
    process.stderr.write("CC_STAND_PLUGIN_DATA_DIR is not set\n")
    process.exit(1)
  }
  fs.mkdirSync(dataDir, { recursive: true })
  const logFile = path.join(dataDir, "notes.jsonl")
  const entry = { at: new Date().toISOString(), text }
  fs.appendFileSync(logFile, JSON.stringify(entry) + "\n", "utf8")
  process.stdout.write(JSON.stringify({ ok: true, saved: entry }))
  process.exit(0)
}

process.stdout.write(JSON.stringify({
  ok: true,
  plugin_id: input.plugin_id || "",
  action_id: mode,
  has_data_dir: Boolean(dataDir),
  now: new Date().toISOString(),
}))
`

	if err := os.MkdirAll(filepath.Join(targetDir, "scripts"), 0o755); err != nil {
		return PluginScaffoldResult{}, fmt.Errorf("create plugin dir: %w", err)
	}
	files := []string{"plugin.yaml", "RECIPE.md", "scripts/action.mjs"}
	if err := os.WriteFile(filepath.Join(targetDir, "plugin.yaml"), []byte(manifestYAML), 0o644); err != nil {
		return PluginScaffoldResult{}, err
	}
	if err := os.WriteFile(filepath.Join(targetDir, "RECIPE.md"), []byte(recipeMD), 0o644); err != nil {
		return PluginScaffoldResult{}, err
	}
	if err := os.WriteFile(filepath.Join(targetDir, "scripts", "action.mjs"), []byte(actionScript), 0o755); err != nil {
		return PluginScaffoldResult{}, err
	}

	if opts.WithPage {
		if err := os.MkdirAll(filepath.Join(targetDir, "ui"), 0o755); err != nil {
			return PluginScaffoldResult{}, err
		}
		pageHTML := fmt.Sprintf(`<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1" />
  <title>%s</title>
  <style>
    :root { --bg: #fafaf9; --surface: #fff; --border: #e5e7eb; --text: #111827; --muted: #6b7280; --primary: #2d6a4f; }
    * { box-sizing: border-box; }
    body { margin: 0; padding: 16px; font: 13px/1.5 -apple-system, BlinkMacSystemFont, "Segoe UI", sans-serif; background: var(--bg); color: var(--text); }
    .card { background: var(--surface); border: 1px solid var(--border); border-radius: 10px; padding: 14px; max-width: 680px; }
    button { cursor: pointer; border: 1px solid var(--border); background: var(--surface); color: var(--text); border-radius: 7px; padding: 6px 12px; font-size: 12px; }
    button.primary { background: var(--primary); color: #fff; border-color: var(--primary); }
    pre { margin-top: 12px; padding: 10px; border-radius: 8px; background: rgba(0,0,0,.04); overflow: auto; font-size: 12px; }
  </style>
</head>
<body>
  <div class="card">
    <div style="display:flex;align-items:center;justify-content:space-between;gap:8px;">
      <strong>%s</strong>
      <button id="ping-btn" class="primary">运行 ping</button>
    </div>
    <p style="color:var(--muted);margin:6px 0 0;">沙箱页面通过 postMessage 经宿主代调声明的插件动作。</p>
    <pre id="out">等待调用…</pre>
  </div>
  <script>
    const pending = new Map()
    let seq = 0
    window.addEventListener("message", (ev) => {
      const msg = ev.data || {}
      if (msg.type === "cc-stand:host-init" && msg.palette) {
        const root = document.documentElement.style
        if (msg.palette.background) root.setProperty("--bg", msg.palette.background)
        if (msg.palette.surface) root.setProperty("--surface", msg.palette.surface)
        if (msg.palette.border) root.setProperty("--border", msg.palette.border)
        if (msg.palette.textPrimary) root.setProperty("--text", msg.palette.textPrimary)
        if (msg.palette.textSecondary) root.setProperty("--muted", msg.palette.textSecondary)
        if (msg.palette.primary) root.setProperty("--primary", msg.palette.primary)
      }
      if (msg.type === "cc-stand:plugin-result" && pending.has(msg.request_id)) {
        const { resolve, reject } = pending.get(msg.request_id)
        pending.delete(msg.request_id)
        if (msg.ok) resolve(msg.data)
        else reject(new Error(msg.error || "调用失败"))
      }
    })
    function invoke(action, params = {}) {
      return new Promise((resolve, reject) => {
        const request_id = "req-" + (++seq)
        pending.set(request_id, { resolve, reject })
        window.parent.postMessage({ type: "cc-stand:plugin-call", request_id, action, params }, "*")
      })
    }
    window.parent.postMessage({ type: "cc-stand:plugin-ready" }, "*")
    document.getElementById("ping-btn").addEventListener("click", async () => {
      const out = document.getElementById("out")
      out.textContent = "调用中…"
      try {
        const res = await invoke("ping", {})
        out.textContent = JSON.stringify(res, null, 2)
      } catch (err) {
        out.textContent = "错误：" + err.message
      }
    })
  </script>
</body>
</html>
`, name, name)
		if err := os.WriteFile(filepath.Join(targetDir, "ui", "index.html"), []byte(pageHTML), 0o644); err != nil {
			return PluginScaffoldResult{}, err
		}
		files = append(files, "ui/index.html")
	}

	return PluginScaffoldResult{
		ID:      id,
		Dir:     targetDir,
		Files:   files,
		Check:   CheckPluginDir(targetDir),
		Publish: CheckPluginDirForPublish(targetDir),
	}, nil
}

// CheckPluginDirForPublish 在基础静态校验之外，额外检查社区发布就绪项：
// 1. 禁止冒用官方保留 ID（todos / calendar）；
// 2. 必须提供非空的 RECIPE.md 或 README.md；
// 3. 必须填写 summary、author、category（保证社区索引分类与展示完整）；
// 4. 扫描目录，防止误将 .env / 私钥 / .git / node_modules 打包进发布目录。
func CheckPluginDirForPublish(dir string) PluginCheckReport {
	report := CheckPluginDir(dir)
	if !report.OK || report.Manifest == nil {
		return report
	}
	m := report.Manifest
	if m.ID == "todos" || m.ID == "calendar" {
		report.Errors = append(report.Errors, fmt.Sprintf("插件 id %q 为官方保留标识，不能用于社区发布", m.ID))
	}
	if strings.TrimSpace(m.Summary) == "" {
		report.Errors = append(report.Errors, "发布检查失败：plugin.yaml 缺少 summary 简介")
	}
	if strings.TrimSpace(m.Author) == "" {
		report.Errors = append(report.Errors, "发布检查失败：plugin.yaml 缺少 author 作者署名")
	}
	if strings.TrimSpace(m.Category) == "" {
		report.Warnings = append(report.Warnings, "建议填写 plugin.yaml 的 category 分类（如「办公协同」「关系与知识」「研发效能」），便于在发现页归类")
	}

	hasDoc := false
	for _, name := range []string{"RECIPE.md", "README.md", "readme.md"} {
		p := filepath.Join(report.Path, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Size() > 0 {
			hasDoc = true
			break
		}
	}
	if !hasDoc {
		report.Errors = append(report.Errors, "发布检查失败：缺少非空的 RECIPE.md（或 README.md）说明文档")
	}

	_ = filepath.WalkDir(report.Path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if p == report.Path {
			return nil
		}
		name := d.Name()
		lower := strings.ToLower(name)
		if d.IsDir() {
			if name == ".git" || name == "node_modules" {
				report.Warnings = append(report.Warnings, fmt.Sprintf("目录包含 %q，推送仓库前建议通过 .gitignore 排除", name))
				return filepath.SkipDir
			}
			return nil
		}
		if lower == ".env" || strings.HasPrefix(lower, ".env.") ||
			strings.HasSuffix(lower, ".pem") || strings.HasSuffix(lower, ".key") ||
			lower == "id_rsa" || lower == "id_ed25519" {
			report.Errors = append(report.Errors, fmt.Sprintf("发布检查失败：检测到敏感文件 %q，禁止随插件发布", name))
		}
		return nil
	})

	report.OK = len(report.Errors) == 0
	return report
}
