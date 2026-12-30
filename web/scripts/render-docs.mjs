import { mkdirSync, readFileSync, writeFileSync } from "node:fs"
import { basename, dirname, resolve } from "node:path"
import React from "react"
import { renderToStaticMarkup } from "react-dom/server"
import Markdown from "react-markdown"
import remarkGfm from "remark-gfm"

import {
  createSearchSnippet,
  escapeHTML,
  escapeRegExp,
  highlightSearchText,
  normalizeSearchText,
  occurrenceCount,
  scoreSearchEntry,
  searchDocs,
  tokenizeQuery,
} from "./docs-search.mjs"

const [output, mode] = process.argv.slice(2)
if (!output || (mode && mode !== "--pages")) {
  console.error("usage: node render-docs.mjs <output.html> [--pages]")
  process.exit(2)
}

const repoRoot = resolve(import.meta.dirname, "../..")
const pages = JSON.parse(readFileSync(resolve(import.meta.dirname, "docs-pages.json"), "utf8"))
const slugs = new Set()
for (const { slug, source } of pages) {
  if (typeof slug !== "string" || !/^[a-z0-9]+(?:-[a-z0-9]+)*$/.test(slug)
    || slug === "user-guide" || slugs.has(slug) || source !== `docs/user-guide/${slug}.md`) {
    throw new Error(`Invalid or duplicate document route: ${slug}`)
  }
  slugs.add(slug)
}
// The offline edition retains its original sections, search and hash routes.
const documents = pages.filter((page) => page.legacy)
const sourceToSlug = new Map(documents.map(({ source, slug }) => [basename(source), slug]))
const pageRoutes = new Map(pages.map(({ source, slug }) => [basename(source), slug]))

function nodeText(node) {
  if (typeof node === "string" || typeof node === "number") return String(node)
  if (Array.isArray(node)) return node.map(nodeText).join("")
  if (React.isValidElement(node)) return nodeText(node.props.children)
  return ""
}

function CodeBlock({ children }) {
  const text = nodeText(children).replace(/\n$/, "")
  return React.createElement(
    "div",
    { className: "code-block" },
    React.createElement(
      "div",
      { className: "code-head" },
      React.createElement("span", null, "命令 / Prompt"),
      React.createElement(
        "button",
        { type: "button", "data-copy-prompt": "", "aria-label": "复制代码或 Prompt" },
        "复制",
      ),
    ),
    React.createElement("pre", { tabIndex: 0 }, React.createElement("code", null, text)),
  )
}

function renderDocument(document, index, standalone = false) {
  const sections = []
  let title
  // 与独立文档使用相同的标题锚点。单页内多篇文档可能有同名标题，需加文章前缀。
  const seen = new Set()
  const heading = (tag) => ({ children }) => {
    const anchor = nodeText(children).trim().toLowerCase().replace(/[^\p{L}\p{N}\s-]/gu, "").replace(/\s+/g, "-")
    const base = standalone ? anchor : `${document.slug}--${anchor}`
    let id = base
    for (let i = 1; seen.has(id); i++) id = `${base}-${i}`
    seen.add(id)
    if (tag === "h2") sections.push({ id, label: nodeText(children) })
    const title = React.createElement(tag, { id }, children)
    const task = standalone && document.demo?.anchor === id && document.demo
    if (!task?.example) return title
    const label = "交互演示 · " + task.exampleZh
    return React.createElement(React.Fragment, null, title,
      React.createElement("a", { href: "../../help.html?doc=" + task.example, className: "task-demo" }, label + " ↗"))
  }
  const markdown = document.markdown ?? readFileSync(resolve(repoRoot, document.source), "utf8")
  const article = renderToStaticMarkup(
    React.createElement(
      Markdown,
      {
        remarkPlugins: [remarkGfm],
        components: {
          pre: ({ children }) => standalone ? React.createElement("pre", null, children) : React.createElement(CodeBlock, { children }),
          h1: ({ children }) => {
            title = nodeText(children)
            return React.createElement("h1", null, children)
          },
          h2: heading("h2"),
          h3: heading("h3"),
          h4: heading("h4"),
          a: ({ href = "", children }) => {
            // 交互场景随工作台发布，静态文档保留文中的工作台入口说明。
            if (href.startsWith("?doc=")) return children
            const guide = href.match(/^(?:\.\/)?([\w-]+\.md)(#.*)?$/)
            if (guide) {
              const [, file, hash = ""] = guide
              if (standalone) {
                const slug = pageRoutes.get(file)
                const path = slug ? `../${slug}/` : `../user-guide/${file}`
                return React.createElement("a", { href: path + hash }, children)
              }
              const target = sourceToSlug.get(file)
              if (!target) return React.createElement("a", { href: `./docs/user-guide/${file}${hash}` }, children)
              const route = hash ? `${target}--${hash.slice(1)}` : target
              return React.createElement("a", { href: `#${route}`, "data-doc": target }, children)
            }
            // Pages 仅部署 user-guide，上一层设计文档按 Markdown 源文件的位置解析。
            if (href.startsWith("../")) {
              href = new URL(href, `https://github.com/alibaba/cc-stand/blob/main/${document.source}`).href
            }
            const external = /^https?:\/\//.test(href)
            return React.createElement(
              "a",
              external
                ? { href, target: "_blank", rel: "noopener" }
                : { href },
              children,
            )
          },
        },
      },
      markdown,
    ),
  )
  const content = `<div class="doc${index === 0 ? " active" : ""}" data-doc="${document.slug}"><article>${article}</article></div>`
  return { content, sections, title }
}

if (mode !== "--pages") {
const nav = documents
  .map(
    (document, index) =>
      `<li><a href="#${document.slug}" data-doc="${document.slug}" class="doc-nav${index === 0 ? " active" : ""}"${index === 0 ? ' aria-current="page"' : ""}>${escapeHTML(document.navTitle)}</a></li>`,
  )
  .join("")
const content = documents.map((doc, index) => renderDocument(doc, index).content).join("")
const docTitles = Object.fromEntries(documents.map((document) => [document.slug, document.navTitle]))
const order = documents.map((document) => document.slug)
const searchRuntime = [
  normalizeSearchText,
  tokenizeQuery,
  occurrenceCount,
  scoreSearchEntry,
  searchDocs,
  createSearchSnippet,
  escapeHTML,
  escapeRegExp,
  highlightSearchText,
].map(String).join("\n")

const styles = `  <style>
    :root{color-scheme:light;--bg:#f6f8fb;--surface:#fff;--surface-soft:#f1f5f9;--surface-tint:#f0fdfa;--text:#0b1220;--muted:#64748b;--text-secondary:#475569;--border:#e6ebf2;--border-strong:#cbd5e1;--primary:#0891b2;--primary-light:#06b6d4;--primary-soft:#ecfeff;--accent:#10b981;--purple:#c026d3;--code:#0b1220;--terminal-fg:#e2e8f0;--grad:linear-gradient(120deg,#0891b2 0%,#10b981 55%,#c026d3 120%);--shadow-sm:0 1px 2px rgba(15,23,42,.05);--shadow-md:0 10px 30px rgba(15,23,42,.08);--radius:14px;--topbar:64px}
    *{box-sizing:border-box}html{scroll-behavior:smooth}body{margin:0;background:var(--bg);color:var(--text);font-family:Inter,-apple-system,BlinkMacSystemFont,"Segoe UI",sans-serif;font-size:15px;line-height:1.65;-webkit-font-smoothing:antialiased}
    a{color:var(--primary)}button,input{font:inherit}.skip-link{position:fixed;left:12px;top:-60px;z-index:100;background:var(--code);color:#fff;padding:8px 12px;border-radius:8px}.skip-link:focus{top:8px}
    .topbar{position:sticky;top:0;z-index:100;height:var(--topbar);border-bottom:1px solid var(--border);background:rgba(246,248,251,.85);backdrop-filter:blur(12px);-webkit-backdrop-filter:blur(12px)}.topbar-inner{width:100%;max-width:980px;height:100%;margin:0 auto;padding:0 32px;display:flex;align-items:center;justify-content:space-between}
    .topbar-left{display:flex;align-items:center;gap:12px}.brand{display:flex;align-items:center;gap:9px;color:var(--text);text-decoration:none}.brand-wordmark{font-family:"SFMono-Regular",Menlo,Consolas,monospace;font-size:17px;font-weight:600;letter-spacing:-.02em}.brand-wordmark>span{color:var(--primary)}.brand-context{padding-left:9px;border-left:1px solid var(--border-strong);color:var(--muted);font-size:13px;font-weight:600}
    .nav-toggle{display:none;border:1px solid var(--border);border-radius:8px;background:var(--surface);padding:6px 9px;cursor:pointer}.search-box{position:relative;width:min(340px,42vw)}.search-box input{width:100%;border:1px solid var(--border);border-radius:9px;background:var(--surface-soft);padding:8px 11px;color:var(--text);outline:none}.search-box input:focus{border-color:var(--primary);box-shadow:0 0 0 3px rgba(8,145,178,.12)}
    .search-results{display:none;position:absolute;right:0;top:44px;width:min(460px,84vw);max-height:420px;overflow:auto;overscroll-behavior:contain;-webkit-overflow-scrolling:touch;border:1px solid var(--border);border-radius:10px;background:var(--surface);box-shadow:0 18px 42px rgba(15,23,42,.14)}.search-hit{display:grid;width:100%;padding:10px 13px;border:0;border-bottom:1px solid var(--border);background:transparent;color:inherit;text-align:left;cursor:pointer}.search-hit:last-child{border-bottom:0}.search-hit:hover,.search-hit.active{background:var(--primary-soft)}.search-hit:focus-visible{outline:2px solid var(--primary);outline-offset:-2px}.search-hit-doc{font-size:11px;color:var(--primary);font-weight:700}.search-hit-sec{font-size:14px;font-weight:650}.search-hit-snippet{margin-top:2px;color:var(--muted);font-size:12px;line-height:1.45}.search-hit mark{border-radius:2px;background:#fef3c7;color:inherit;padding:0 1px}.search-empty{padding:14px;color:var(--muted)}
    .shell{display:grid;grid-template-columns:230px minmax(0,820px) 210px;justify-content:center;min-height:calc(100vh - var(--topbar))}.sidebar{position:sticky;top:var(--topbar);align-self:start;height:calc(100vh - var(--topbar));padding:30px 20px;border-right:1px solid var(--border)}.sidebar-title{margin:0 0 10px;padding:0 10px;color:var(--muted);font-size:11px;font-weight:800;letter-spacing:.12em;text-transform:uppercase}.sidebar ul,.toc ul{list-style:none;margin:0;padding:0}.doc-nav{display:block;margin:3px 0;padding:8px 10px;border-left:3px solid transparent;border-radius:8px;color:var(--muted);font-size:14px;text-decoration:none}.doc-nav:hover,.doc-nav.active{border-left-color:var(--primary);background:var(--surface-tint);color:var(--primary);font-weight:700}
    .content{min-width:0;padding:40px 48px 80px;border-right:1px solid var(--border);background:var(--surface)}.doc{display:none;overflow-wrap:anywhere}.doc.active{display:block}.doc article>h1{margin:0 0 14px;background:var(--grad);background-clip:text;-webkit-background-clip:text;color:transparent;font-size:38px;font-weight:800;line-height:1.15;letter-spacing:-.02em}.doc article>h1+p{margin:0 0 40px;color:var(--text-secondary);font-size:16.5px}.doc h2{position:relative;margin:46px 0 14px;padding:4px 0 0 14px;color:var(--text);font-size:23px;font-weight:700;line-height:1.3;scroll-margin-top:86px}.doc h2::before{position:absolute;left:0;top:9px;width:4px;height:18px;border-radius:999px;background:var(--grad);content:""}.doc h3{margin:28px 0 10px;color:var(--text);font-size:17px;font-weight:700}.doc p,.doc li{color:var(--text-secondary)}.doc ul,.doc ol{padding-left:1.4rem}.doc li{margin:5px 0}.doc strong{color:var(--text)}.doc table{width:100%;border-collapse:collapse;margin:18px 0;border-radius:10px;font-size:14px;box-shadow:var(--shadow-sm)}.doc th,.doc td{padding:9px 10px;border:1px solid var(--border);text-align:left;vertical-align:top}.doc th{background:var(--surface-soft);color:var(--text)}.doc code{font-family:ui-monospace,SFMono-Regular,Menlo,monospace}.doc :not(pre)>code{border-radius:5px;background:var(--surface-soft);padding:2px 5px;color:#0e7490}.doc blockquote{margin:18px 0;padding:1px 16px;border-left:4px solid var(--primary);background:var(--surface-tint)}
    .code-block{margin:18px 0 26px;overflow:hidden;border:1px solid #243044;border-radius:var(--radius);background:var(--code);color:var(--terminal-fg);box-shadow:var(--shadow-md)}.code-head{display:flex;align-items:center;justify-content:space-between;padding:7px 10px;border-bottom:1px solid #334155;color:#94a3b8;font-size:12px}.code-head button{border:1px solid #475569;border-radius:6px;background:#1e293b;color:#e2e8f0;padding:4px 9px;cursor:pointer}.code-head button:focus-visible{outline:2px solid #22d3ee;outline-offset:2px}.code-block pre{margin:0;padding:15px;white-space:pre-wrap;overflow-wrap:anywhere;overflow:auto;font-size:12px;line-height:1.65}
    .toc{position:sticky;top:var(--topbar);align-self:start;height:calc(100vh - var(--topbar));padding:32px 20px}.toc-title{margin:0 0 10px;color:var(--muted);font-size:11px;font-weight:800;letter-spacing:.1em;text-transform:uppercase}.toc a{display:block;padding:5px 0;color:var(--muted);font-size:12px;text-decoration:none}.toc a:hover{color:var(--primary)}
    .doc h3,.doc h4{scroll-margin-top:86px}
    #copy-status{position:fixed;right:20px;bottom:20px;z-index:60;border-radius:8px;background:var(--code);color:#fff;padding:9px 13px;opacity:0;pointer-events:none;transition:opacity .15s}#copy-status.visible{opacity:1}
    @media(max-width:1050px){.shell{grid-template-columns:220px minmax(0,820px)}.toc{display:none}}
    @media(max-width:760px){.topbar-inner{padding:0 14px}.nav-toggle{display:block}.brand-context{display:none}.search-box{width:min(260px,62vw)}.shell{display:block}.sidebar{display:none;position:fixed;left:0;top:var(--topbar);z-index:35;width:min(290px,82vw);height:calc(100vh - var(--topbar));background:var(--surface);box-shadow:18px 0 38px rgba(15,23,42,.16)}.sidebar.open{display:block}.content{padding:30px 20px 70px;border-right:0}.doc article>h1{font-size:29px}.doc article>h1+p{font-size:15px}.doc h2{margin-top:38px;font-size:21px}.doc table{display:block;overflow-x:auto}.search-results{position:fixed;left:14px;right:14px;top:60px;width:auto}}
    @media(prefers-reduced-motion:reduce){html{scroll-behavior:auto}*{transition-duration:.01ms!important}}
  </style>`

const copyRuntime = `
    const copyStatus = document.getElementById("copy-status");
    let resetCopy;

    async function copyText(text) {
      try {
        if (navigator.clipboard && window.isSecureContext) {
          await navigator.clipboard.writeText(text);
          return true;
        }
      } catch {}
      const area = document.createElement("textarea");
      area.value = text;
      area.setAttribute("readonly", "");
      area.style.position = "fixed";
      area.style.opacity = "0";
      document.body.appendChild(area);
      area.select();
      let ok = false;
      try { ok = document.execCommand("copy"); } catch {}
      area.remove();
      return ok;
    }

    document.addEventListener("click", async function (event) {
      const button = event.target.closest("[data-copy-prompt]");
      if (!button) return;
      const ok = await copyText(button.closest(".code-block").querySelector("code").textContent);
      if (!button.isConnected) return;
      resetCopy?.();
      const en = document.documentElement.lang === "en";
      button.textContent = en ? (ok ? "Copied" : "Copy failed") : (ok ? "已复制" : "复制失败");
      copyStatus.textContent = ok ? button.textContent : (en ? "Select the code and copy it manually." : "复制失败，请手动选择内容");
      copyStatus.classList.add("visible");
      resetCopy = () => {
        clearTimeout(timer);
        button.textContent = en ? "Copy" : "复制";
        copyStatus.classList.remove("visible");
        resetCopy = undefined;
      };
      const timer = setTimeout(resetCopy, 1800);
    });
`

const html = `<!doctype html>
<html lang="zh-CN">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="icon" href="./favicon.svg" type="image/svg+xml">
  <title>cc-stand Docs</title>
${styles}
</head>
<body>
  <a class="skip-link" href="#main-content">跳转到主要内容</a>
  <header class="topbar">
    <div class="topbar-inner">
      <div class="topbar-left">
        <button class="nav-toggle" type="button" aria-label="切换文档导航" aria-expanded="false" aria-controls="sidebar">☰</button>
        <a class="brand" href="./"><span class="brand-wordmark"><span>cc</span>-stand</span><span class="brand-context">Docs</span></a>
      </div>
      <div class="search-box" role="search">
        <input id="search-input" type="search" role="combobox" aria-label="搜索文档" placeholder="搜索文档…" autocomplete="off" aria-autocomplete="list" aria-haspopup="listbox" aria-expanded="false" aria-controls="search-results">
        <div id="search-results" class="search-results" role="listbox" aria-label="搜索结果"></div>
      </div>
    </div>
  </header>
  <div class="shell">
    <aside class="sidebar" id="sidebar"><p class="sidebar-title">文档</p><nav aria-label="文档导航"><ul>${nav}</ul></nav></aside>
    <main class="content" id="main-content">${content}</main>
    <aside class="toc" aria-labelledby="toc-heading"><p class="toc-title" id="toc-heading">本页目录</p><nav aria-label="本页目录"><ul id="toc-list"></ul></nav></aside>
  </div>
  <div id="copy-status" role="status" aria-live="polite"></div>
  <script>
    ${searchRuntime}

    const docTitles = ${JSON.stringify(docTitles).replaceAll("<", "\\u003c")};
    const order = ${JSON.stringify(order)};
    const tocList = document.getElementById("toc-list");
    const searchInput = document.getElementById("search-input");
    const searchResults = document.getElementById("search-results");
    const sidebar = document.getElementById("sidebar");
    const navToggle = document.querySelector(".nav-toggle");

    function showDoc(route, updateHash) {
      const slug = route.split("--", 1)[0];
      if (!order.includes(slug)) return showDoc(order[0], false);
      document.querySelectorAll(".doc").forEach(function (doc) {
        doc.classList.toggle("active", doc.dataset.doc === slug);
      });
      document.querySelectorAll(".doc-nav").forEach(function (link) {
        const active = link.dataset.doc === slug;
        link.classList.toggle("active", active);
        if (active) link.setAttribute("aria-current", "page");
        else link.removeAttribute("aria-current");
      });
      const doc = document.querySelector('.doc[data-doc="' + slug + '"]');
      const sections = Array.from(doc.querySelectorAll("h2[id]"));
      tocList.innerHTML = sections.map(function (heading) {
        return '<li><a href="#' + heading.id + '" data-section="' + heading.id + '">' + escapeHTML(heading.textContent) + '</a></li>';
      }).join("");
      document.title = docTitles[slug] + " · cc-stand Docs";
      if (updateHash !== false) history.replaceState(null, "", "#" + route);
      let heading;
      try { heading = document.getElementById(decodeURIComponent(route)); } catch {}
      if (heading && doc.contains(heading)) heading.scrollIntoView();
      else window.scrollTo(0, 0);
      sidebar.classList.remove("open");
      navToggle.setAttribute("aria-expanded", "false");
    }

    document.addEventListener("click", function (event) {
      const docLink = event.target.closest("a[data-doc]");
      if (docLink) {
        event.preventDefault();
        showDoc(docLink.hash.slice(1), true);
        return;
      }
      const sectionLink = event.target.closest("[data-section]");
      if (sectionLink) {
        event.preventDefault();
        document.getElementById(sectionLink.dataset.section).scrollIntoView({ behavior: "smooth" });
      }
    });

    navToggle.addEventListener("click", function () {
      const open = !sidebar.classList.contains("open");
      sidebar.classList.toggle("open", open);
      navToggle.setAttribute("aria-expanded", String(open));
    });

    const searchIndex = [];
    let searchHits = [];
    let activeSearchIndex = -1;
    order.forEach(function (slug) {
      const doc = document.querySelector('.doc[data-doc="' + slug + '"]');
      searchIndex.push({
        slug: slug,
        id: "",
        docTitle: docTitles[slug],
        title: docTitles[slug],
        text: doc.innerText,
        kind: "document"
      });
      doc.querySelectorAll("h2[id]").forEach(function (heading) {
        const sectionText = [];
        let node = heading.nextElementSibling;
        while (node && node.tagName !== "H2") {
          sectionText.push(node.innerText || node.textContent);
          node = node.nextElementSibling;
        }
        searchIndex.push({
          slug: slug,
          id: heading.id,
          docTitle: docTitles[slug],
          title: heading.textContent,
          text: sectionText.join(" "),
          kind: "section"
        });
      });
    });

    function closeSearchResults() {
      searchResults.style.display = "none";
      searchInput.setAttribute("aria-expanded", "false");
      searchInput.removeAttribute("aria-activedescendant");
      searchHits = [];
      activeSearchIndex = -1;
    }

    function activateSearchHit(index) {
      const options = Array.from(searchResults.querySelectorAll(".search-hit"));
      if (!options.length) return;
      activeSearchIndex = (index + options.length) % options.length;
      options.forEach(function (option, optionIndex) {
        const active = optionIndex === activeSearchIndex;
        option.classList.toggle("active", active);
        option.setAttribute("aria-selected", String(active));
      });
      const active = options[activeSearchIndex];
      searchInput.setAttribute("aria-activedescendant", active.id);
      active.scrollIntoView({ block: "nearest" });
    }

    function chooseSearchHit(hit) {
      showDoc(hit.dataset.hitDoc, true);
      if (hit.dataset.hitSection) {
        setTimeout(function () {
          document.getElementById(hit.dataset.hitSection).scrollIntoView();
        }, 0);
      }
      searchInput.value = "";
      closeSearchResults();
      searchInput.focus();
    }

    function renderSearchResults(query) {
      searchHits = searchDocs(searchIndex, query, 10);
      const terms = tokenizeQuery(query);
      searchResults.innerHTML = searchHits.length ? searchHits.map(function (hit, index) {
        const sectionTitle = hit.kind === "document" ? "文档首页" : hit.title;
        const snippet = createSearchSnippet(hit.text, terms, 88);
        return '<button type="button" class="search-hit" id="search-hit-' + index + '" role="option" aria-selected="false" tabindex="-1" data-hit-doc="' + escapeHTML(hit.slug) + '" data-hit-section="' + escapeHTML(hit.id) + '"><span class="search-hit-doc">' + highlightSearchText(hit.docTitle, terms) + '</span><span class="search-hit-sec">' + highlightSearchText(sectionTitle, terms) + '</span><span class="search-hit-snippet">' + highlightSearchText(snippet, terms) + '</span></button>';
      }).join("") : '<div class="search-empty">没有匹配内容</div>';
      searchResults.style.display = "block";
      searchInput.setAttribute("aria-expanded", "true");
      activeSearchIndex = -1;
      searchInput.removeAttribute("aria-activedescendant");
    }

    searchInput.addEventListener("input", function () {
      if (!tokenizeQuery(searchInput.value).length) {
        closeSearchResults();
        return;
      }
      renderSearchResults(searchInput.value);
    });

    searchInput.addEventListener("keydown", function (event) {
      if (event.key === "ArrowDown" || event.key === "ArrowUp") {
        if (!searchHits.length) return;
        event.preventDefault();
        const step = event.key === "ArrowDown" ? 1 : -1;
        activateSearchHit(activeSearchIndex === -1 && step < 0 ? searchHits.length - 1 : activeSearchIndex + step);
      } else if (event.key === "Enter" && activeSearchIndex >= 0) {
        event.preventDefault();
        chooseSearchHit(searchResults.querySelectorAll(".search-hit")[activeSearchIndex]);
      } else if (event.key === "Escape") {
        closeSearchResults();
      }
    });

    searchResults.addEventListener("click", function (event) {
      const hit = event.target.closest("[data-hit-doc]");
      if (!hit) return;
      chooseSearchHit(hit);
    });

${copyRuntime}

    document.addEventListener("keydown", function (event) {
      if ((event.metaKey || event.ctrlKey) && event.key.toLowerCase() === "k") {
        event.preventDefault();
        searchInput.focus();
      }
      if (event.key === "Escape") {
        closeSearchResults();
        sidebar.classList.remove("open");
        navToggle.setAttribute("aria-expanded", "false");
      }
    });

    showDoc(location.hash.slice(1), false);
  </script>
</body>
</html>
`

writeFileSync(output, html)
console.log(`rendered ${documents.length} Markdown documents -> ${output}`)

}

// 文章正文供搜索引擎和无脚本浏览器直接阅读，交互界面统一由 DemoDocument 渲染。
function renderPage(index) {
  const page = pages[index]
  const home = page ? "../../" : "../"
  const base = page ? "../" : "./"
  const slug = page?.slug ?? "README"
  const canonical = "https://alibaba.github.io/cc-stand/docs/" + (page ? page.slug + "/" : "")
  const { title, content, sections } = page ? renderDocument(page, 0, true)
    : { title: "文档总览", content: "", sections: [] }
  const heading = escapeHTML(title)
  const description = escapeHTML(page?.description ?? "cc-stand 使用指南与交互演示")
  const list = pages.map(item => `<li><a class="doc-nav" href="${base}${item.slug}/"${item === page ? ' aria-current="page"' : ""}>${escapeHTML(item.navTitle)}</a></li>`).join("")
  const toc = sections.map(({ id, label }) => `<li><a href="#${id}">${escapeHTML(label)}</a></li>`).join("")
  const adjacent = (item, rel) => item ? `<a rel="${rel}" href="../${item.slug}/">${escapeHTML(item.navTitle)}</a>` : ""
  return `<!doctype html>
<html lang="zh-CN" data-theme="light">
<head>
  <meta charset="utf-8">
  <meta name="viewport" content="width=device-width, initial-scale=1">
  <link rel="icon" href="${home}brand/mark.svg" type="image/svg+xml">
  <link rel="canonical" href="${canonical}">
  <title>${heading} · cc-stand</title>
  <meta name="description" content="${description}">
  <meta property="og:type" content="${page ? "article" : "website"}">
  <meta property="og:url" content="${canonical}">
  <meta property="og:title" content="${heading} · cc-stand">
  <meta property="og:description" content="${description}">
  <meta name="theme-color" content="#fbfaf6">
  <link rel="stylesheet" href="${base}reader.css">
  <script type="module" src="${base}reader.js"></script>
  <style>
    #root[data-guide] > main { font: 1rem/1.75 system-ui,sans-serif; margin:auto; max-width:52rem; padding:2rem 5%; overflow-wrap:anywhere; }
    #root[data-guide] > main :is(pre,table) { display:block; overflow:auto; }
    #root[data-guide] > main a { color:#16654c; text-decoration:underline; }
    #root[data-guide] > main :is(h1,h2,h3) { font-weight:bold; margin:1.4em 0 .6em; }
    #root[data-guide] > main h1 { font-size:1.8rem; }
    #root[data-guide] > main h2 { font-size:1.35rem; }
    #root[data-guide] > main p { margin:.8em 0; }
    #root[data-guide] > main nav { display:flex; justify-content:space-between; }
    html:has(#root > main),body:has(#root > main),#root:has(> main) { height:auto; overflow:visible; }
  </style>
</head>
<body>
  <div id="root" data-guide="${slug}">
    <main id="main-content">
      <a href="${home}">cc-stand</a> / <a href="${base}">文档</a>
      ${page ? `<details><summary>全部文档</summary><ul>${list}</ul></details>
      <details class="toc"><summary>本页目录</summary><ul>${toc}</ul></details>
      ${content}
      <nav>${adjacent(pages[index - 1], "prev")}${adjacent(pages[index + 1], "next")}</nav>` : `<h1>${heading}</h1><ul>${list}</ul>`}
    </main>
  </div>
</body>
</html>
`
}

if (mode === "--pages") {
  const docs = resolve(dirname(output), "docs")
  mkdirSync(docs, { recursive: true })
  writeFileSync(resolve(docs, "index.html"), renderPage(-1))
  pages.forEach((page, index) => {
    const folder = resolve(docs, page.slug)
    mkdirSync(folder, { recursive: true })
    writeFileSync(resolve(folder, "index.html"), renderPage(index))
  })
  // 旧书签使用 #文章--标题。网址保留章节与语言，站点只提供一个阅读入口。
  writeFileSync(output, `<!doctype html><html lang="zh-CN"><meta charset="utf-8">
<title>cc-stand 文档</title><a href="./docs/">文档</a>
<script>
  const [slug, ...parts] = location.hash.slice(1).split("--")
  const guide = ${JSON.stringify([...slugs])}.includes(slug) ? slug + "/" : ""
  location.replace("./docs/" + guide + location.search + (parts.length ? "#" + parts.join("--") : ""))
</script></html>`)
  console.log(`rendered ${pages.length} guides -> ${docs}/`)
}
