import { defineConfig } from "vite"
import react from "@vitejs/plugin-react"
import tailwindcss from "@tailwindcss/vite"
import path from "node:path"
import { a2uiSandbox } from "./a2ui-sandbox"

export default defineConfig({
  plugins: [a2uiSandbox(), react(), tailwindcss()],
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "src"),
    },
  },
  server: {
    port: Number(process.env.PORT) || 5173,
    proxy: {
      "/api": {
        target: "http://localhost:8420",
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
