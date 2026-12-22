import { defineConfig } from "vite"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"
import path from "node:path"

export default defineConfig({
  plugins: [react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "src"),
    },
  },
  server: {
    port: Number(process.env.PORT) || 5173,
    proxy: {
      // 不改 Host：后端按 Origin 和 Host 是否一致认出控制台页面，改了会把本人的操作当成别的网页
      "/api": {
        target: "http://localhost:8420",
        changeOrigin: false,
      },
    },
  },
  build: {
    outDir: "dist",
  },
})
