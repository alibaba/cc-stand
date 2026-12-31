import { readFileSync } from "node:fs"
import { createRequire } from "node:module"
import type { Plugin } from "vite"

// McpApp 的外层代理必须保持独立页面和相对脚本路径，不能经 SPA fallback 或 Vite HTML 转换。
export function a2uiSandbox(): Plugin {
  const resolve = createRequire(import.meta.url).resolve
  const files = ["sandbox.html", "sandbox.js"].map(name => ({
    fileName: "a2ui-sandbox/" + name,
    source: readFileSync(resolve("@a2ui/sandbox/sandbox/" + name)),
    type: name.endsWith(".js") ? "text/javascript" : "text/html",
  }))
  return {
    name: "a2ui-sandbox",
    configureServer(server) {
      server.middlewares.use((req, res, next) => {
        const path = req.url?.split("?")[0]
        const file = files.find(f => path === "/" + f.fileName)
        if (!file) return next()
        res.setHeader("Content-Type", file.type + "; charset=utf-8")
        res.end(file.source)
      })
    },
    generateBundle() {
      for (const { fileName, source } of files) this.emitFile({ type: "asset", fileName, source })
    },
  }
}
