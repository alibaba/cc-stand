import { createServer, defineConfig, type Plugin } from "vite"
import react from "@vitejs/plugin-react"
import { legacyPlayerIds, roadmapPlayerIds } from "./src/demo/roadmap/mode"
import tailwindcss from "@tailwindcss/vite"
import path from "node:path"

function productDemoMiddleware(): Plugin {
  // 场景、设计和使用文档用本仓库的正式前端 web/；要对照别的版本时用 CC_STAND_PRODUCT_WEB_ROOT 指定
  const productRoot = path.resolve(process.env.CC_STAND_PRODUCT_WEB_ROOT || path.join(__dirname, "../web"))
  const productBase = "/__product/"

  return {
    name: "cc-stand-product-demo",
    async configureServer(server) {
      const httpServer = server.httpServer
      if (!httpServer) throw new Error("The demo needs a shared HTTP server")

      const product = await createServer({
        root: productRoot,
        base: productBase,
        mode: "demo",
        server: { middlewareMode: true, hmr: { server: httpServer } },
      })
      const close = server.close.bind(server)
      server.close = async () => {
        try {
          await product.close()
        } finally {
          await close()
        }
      }

      server.middlewares.use((request, response, next) => {
        const url = new URL(request.url ?? "/", "http://localhost")
        if (url.pathname.startsWith(productBase)) {
          product.middlewares(request, response, next)
          return
        }

        const playerEntry = url.pathname === "/" || url.pathname === "/help/demo"
        // 路线图剧本由本目录回答，场景、设计和使用文档交给正式前端 web/；session-triggers 是已清理的历史剧本，旧网址仍走路线图
        if (request.method !== "GET" || !playerEntry || roadmapPlayers.includes(url.searchParams.get("player") ?? "")) {
          next()
          return
        }

        request.url = `${productBase}index.html${url.search}`
        product.middlewares(request, response, next)
      })
    },
  }
}

const roadmapPlayers: string[] = [...roadmapPlayerIds, ...legacyPlayerIds]

export default defineConfig(({ mode }) => ({
  plugins: [react(), tailwindcss(), ...(mode === "demo" ? [productDemoMiddleware()] : [])],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "src"),
    },
  },
  server: {
    port: Number(process.env.PORT) || (mode === "demo" ? 5189 : 5188),
  },
  build: {
    outDir: mode === "demo" ? "dist-demo" : "dist",
  },
}))
