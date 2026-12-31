import { defineConfig } from "vite"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"
import path from "node:path"
import { a2uiSandbox } from "./a2ui-sandbox"

const src = path.resolve(__dirname, "src")
const root = path.join(src, "demo")

export default defineConfig({
  root,
  publicDir: path.resolve(__dirname, "public"),
  cacheDir: path.resolve(__dirname, "node_modules/.vite-demo"),
  plugins: [a2uiSandbox(), react(), tailwindcss()],
  resolve: {
    alias: {
      "@/api/transport": path.join(root, "transport.ts"),
      "@": src,
    },
  },
  // 使用正式控制台组件与用户指南，但不代理业务请求。
  server: { fs: { allow: [__dirname, path.resolve(__dirname, "../docs/user-guide")] } },
  build: {
    outDir: path.resolve(__dirname, "dist-demo"),
    emptyOutDir: true,
    rollupOptions: { output: { inlineDynamicImports: true } },
  },
})
