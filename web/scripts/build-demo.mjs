import fs from "node:fs"
import path from "node:path"

const root = path.resolve(import.meta.dirname, "..")
const dist = path.join(root, "dist-demo")
const assets = path.join(dist, "assets")
const jsName = fs.readdirSync(assets).find((name) => name.endsWith(".js"))
const cssName = fs.readdirSync(assets).find((name) => name.endsWith(".css"))
if (!jsName || !cssName) throw new Error("Demo build assets are missing")

const css = fs.readFileSync(path.join(assets, cssName), "utf8").replaceAll("</style", "<\\/style")
const js = fs.readFileSync(path.join(assets, jsName), "utf8").replaceAll("</script", "<\\/script")
const favicon = fs.readFileSync(path.join(dist, "favicon.svg")).toString("base64")
const scriptDir = path.join(root, "src", "demo")
const scripts = fs.readdirSync(scriptDir)
  .filter((name) => name.endsWith(".script.json"))
  .map((name) => JSON.parse(fs.readFileSync(path.join(scriptDir, name), "utf8")))
fs.writeFileSync(path.join(dist, "demo-scripts.json"), JSON.stringify(scripts, null, 2))
function renderDemo(online) {
  return `<!doctype html>
<html lang="zh-CN">
  <head>
    <meta charset="UTF-8" />
    <meta name="viewport" content="width=device-width, initial-scale=1.0" />
    <meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src ${online ? "'self'" : "'unsafe-inline'"}; style-src 'self' 'unsafe-inline'; img-src data: blob:; font-src data:; connect-src 'none'; frame-src 'self' file:; worker-src blob:; object-src 'none'; base-uri 'none'; form-action 'none'" />
    <link rel="icon" type="image/svg+xml" href="data:image/svg+xml;base64,${favicon}" />
    <title>cc-stand 控制台 · Demo</title>
    ${online ? '<link rel="stylesheet" href="./docs/reader.css">' : `<style>${css}</style>`}
  </head>
  <body>
    <div id="root">
      <noscript>
        <main style="max-width:36rem;max-height:100%;overflow:auto;margin:auto;padding:2rem 1.25rem;font-size:1rem;line-height:1.8">
          <h1 style="font-size:1.25rem;font-weight:600">cc-stand 文档</h1>
          <p>交互演示和文档搜索需要 JavaScript。可直接阅读<a style="color:var(--color-primary);text-decoration:underline" href="https://alibaba.github.io/cc-stand/docs/getting-started/" rel="noreferrer">入门指南</a>，从目录打开其他文档。</p>
        </main>
      </noscript>
    </div>
    ${online ? '<script type="module" src="./docs/reader.js"></script>' : `<script type="module">${js}</script>`}
  </body>
</html>
`
}
const target = path.join(dist, "cc-stand-demo.html")
fs.writeFileSync(target, renderDemo(false))
console.log(`Built ${path.relative(root, target)}`)

// 官网文章和演示共用同一份可缓存的客户端，离线下载仍使用内联单文件。
const pages = path.join(dist, "pages")
const reader = path.join(pages, "docs")
fs.mkdirSync(reader, { recursive: true })
fs.copyFileSync(path.join(assets, cssName), path.join(reader, "reader.css"))
fs.copyFileSync(path.join(assets, jsName), path.join(reader, "reader.js"))
fs.writeFileSync(path.join(pages, "help.html"), renderDemo(true))
