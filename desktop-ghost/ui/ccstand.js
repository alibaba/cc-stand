// cc-stand API client + timeline derivation, ported from ghost_bar_remote.py.

const KEEP_STATUS = new Set(["draft", "pending_reply", "processing", "failed"]);

export class CcStand {
  constructor(base) {
    this.setBase(base);
  }
  setBase(base) {
    this.base = (base || "").replace(/\/+$/, "");
  }
  async _get(path) {
    const r = await fetch(this.base + path, { method: "GET" });
    if (!r.ok) throw new Error(`${path} -> ${r.status}`);
    return r.json();
  }
  async _post(path, body) {
    const r = await fetch(this.base + path, {
      method: "POST",
      headers: { "Content-Type": "application/json" },
      body: JSON.stringify(body || {}),
    });
    return r.status;
  }
  async inbox() {
    const data = await this._get("/api/inbox");
    return Array.isArray(data) ? data : data.items || [];
  }
  async item(id) {
    return this._get(`/api/inbox/${id}`);
  }
  ignore(id) {
    return this._post(`/api/inbox/${id}/ignore`, {});
  }
  instruction(id, content) {
    return this._post(`/api/inbox/${id}/instruction`, { content });
  }
}

export function isActionable(item) {
  if (!item) return false;
  if (!["draft", "pending_reply"].includes(item.status)) return false;
  if (!item.reply_draft) return false;
  if (item.sent_at) return false;
  return true;
}

export function isLive(item) {
  return item && KEEP_STATUS.has(item.status) && !item.sent_at;
}

// ---------- chainSteps (ported) ----------

function firstLine(s, n = 48) {
  if (!s) return "";
  let l = String(s).split("\n", 1)[0];
  if (l.length > n) return l.slice(0, n - 1) + "…";
  return l;
}

const TOOL_MAP = {
  bash: "运行命令", shell: "运行命令", execute: "运行命令", run_command: "运行命令",
  read: "读取文件", read_file: "读取文件", readfile: "读取文件",
  write: "写入文件", write_file: "写入文件", writefile: "写入文件", create_file: "写入文件",
  edit: "编辑文件", str_replace: "编辑文件", str_replace_editor: "编辑文件", strreplace: "编辑文件",
  grep: "搜索", search: "搜索", ripgrep: "搜索", glob: "搜索", find_files: "搜索",
};

function compactCommand(cmd) {
  if (!cmd) return "";
  const parts = String(cmd).split(/\s+/);
  for (let i = 0; i < parts.length; i++) {
    const base = parts[i].split("/").pop();
    if (base === "cc-stand" && i + 1 < parts.length) {
      return `cc-stand ${parts[i + 1]}`;
    }
  }
  return firstLine(cmd, 60);
}

function toolLabelAndDetail(ev) {
  const name = (ev.tool_name || "tool").toLowerCase();
  let raw = ev.raw_tool_input || {};
  if (typeof ev.tool_input === "string" && !Object.keys(raw).length) {
    try { raw = JSON.parse(ev.tool_input) || {}; } catch { raw = {}; }
  }
  const get = (...keys) => {
    for (const k of keys) {
      const v = raw && typeof raw === "object" ? raw[k] : null;
      if (typeof v === "string" && v.trim()) return v.trim();
    }
    return "";
  };
  let label = TOOL_MAP[name] || ev.tool_name || "tool";
  let detail = "";
  if (["bash", "shell", "execute", "run_command"].includes(name)) {
    const cmd = get("command", "cmd") || ev.tool_input || "";
    if (ev.type === "tool_result") label = "命令输出";
    detail = compactCommand(cmd);
  } else if (["read", "read_file", "readfile"].includes(name)) {
    detail = get("path", "file_path", "filename");
  } else if (["write", "write_file", "writefile", "create_file"].includes(name)) {
    detail = get("path", "file_path", "filename");
  } else if (["edit", "str_replace", "str_replace_editor", "strreplace"].includes(name)) {
    detail = get("path", "file_path", "filename");
  } else if (["grep", "search", "ripgrep", "glob", "find_files"].includes(name)) {
    detail = get("pattern", "query", "glob_pattern");
  } else {
    detail = firstLine(ev.tool_input || "", 60) || firstLine(ev.content || "", 60);
  }
  return { label, detail };
}

export function chainSteps(events) {
  if (!events || !events.length) return [];
  const steps = [];
  for (const ev of events) {
    const role = ev.role;
    const typ = ev.type || "";
    const isTool = !!ev.tool_name;
    const isText = typ === "text" && role === "proxy";
    const isResult = typ === "result" && role === "proxy";
    if (!(isTool || isText || isResult)) continue;
    if (isTool) {
      const { label, detail } = toolLabelAndDetail(ev);
      let d;
      if (ev.tool_status) d = ev.tool_status;
      else if (ev.tool_result) d = firstLine(ev.tool_result, 48);
      else d = detail;
      steps.push({ label, detail: d, type: "tool", error: ev.error });
    } else if (isText) {
      steps.push({ label: "消息", detail: firstLine(ev.content || "", 48), type: "text", error: ev.error });
    } else {
      steps.push({ label: "完成", detail: firstLine(ev.content || "", 48), type: "result", error: ev.error });
    }
  }
  // de-dup trailing text+result
  if (steps.length >= 2 && steps[steps.length - 2].type === "text" && steps[steps.length - 1].type === "result") {
    steps.splice(steps.length - 2, 1);
  }
  return steps;
}

// glyph + semantic class for a step
export function stepGlyph(step) {
  if (step.error) return { g: "✕", cls: "g-error" };
  switch (step.type) {
    case "text": return { g: "▪", cls: "g-text" };
    case "result": return { g: "✓", cls: "g-result" };
    case "tool": return { g: "▸", cls: "g-tool" };
    default: return { g: "·", cls: "g-default" };
  }
}

// ---------- conversation matching (ported) ----------

function normalize(s) {
  if (!s) return "";
  return s.replace(/[\s()（）\[\]【】：:,.。、\-_·]/g, "").toLowerCase();
}

export function matchSubscription(convTitle, subsNames) {
  if (!convTitle) return null;
  const ct = normalize(convTitle);
  const inner = [...convTitle.matchAll(/[(（]([^)）]+)[)）]/g)].map((m) => normalize(m[1]));
  for (const name of subsNames) {
    const n = normalize(name);
    if (!n) continue;
    if (n.includes(ct) || ct.includes(n)) return name;
    for (const innv of inner) {
      if (innv && (innv.includes(n) || n.includes(innv))) return name;
    }
  }
  return null;
}

export function itemStatusLabel(item) {
  if (!item) return "无待处理";
  if (item.sent_at) return "已发送";
  switch (item.status) {
    case "draft": return "草稿待审批";
    case "pending_reply": return "待回复";
    case "processing": return "生成中…";
    case "failed": return "生成失败";
    default: return item.status || "";
  }
}
