import { defineConfig } from "vite"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"
import path from "node:path"

const apiTarget = "http://localhost:8420"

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
      // Keep Host aligned with the browser's Origin for owner confirmation.
      "/api/star-prompt": { target: apiTarget, changeOrigin: false },
      "/api": {
        target: apiTarget,
        changeOrigin: true,
      },
    },
  },
  build: {
    outDir: "dist",
    rollupOptions: {
      output: {
        onlyExplicitManualChunks: true,
        manualChunks(id) {
          if (id.includes("node_modules/@mermaid-js/")) return "mermaid"
          if (id.includes("node_modules/@codemirror/legacy-modes/")) return "code-modes"
        },
      },
    },
  },
})
