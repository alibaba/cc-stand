import { defineConfig } from "vitest/config"
import path from "node:path"

export default defineConfig({
  // 帮助中心测试与 vite.demo.config.ts 使用同一份 Markdown；插件沙箱测试直接运行脚手架里的示例页面。
  server: { fs: { allow: [__dirname, path.resolve(__dirname, "../docs/user-guide"), path.resolve(__dirname, "../bridge")] } },
  resolve: {
    alias: {
      "@": path.resolve(__dirname, "src"),
    },
  },
  test: {
    environment: "jsdom",
    include: ["src/**/*.test.{ts,tsx}"],
    setupFiles: ["./src/test/jsdom-storage.ts", "@testing-library/jest-dom/vitest"],
    // Declared budget instead of vitest's 5s default. Four jsdom tests that wait
    // on tooltip/hover and version-polling timers measured 5.2–6.5s on a
    // different dependency resolution (npm-installed tree, Node 22.23.2) while
    // passing in a few hundred ms under the pnpm-resolved tree CI uses. They were
    // therefore flaky by construction, and `make test-web-ci` now runs them on
    // every pre-test — a gate that reddens for timing margin sends whoever is on
    // call to the wrong module. Raising the budget is the honest fix: the
    // assertions still fail on a real hang, they just get the stated time.
    testTimeout: 20000,
  },
})
