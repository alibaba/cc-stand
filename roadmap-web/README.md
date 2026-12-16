# 路线图原型

cc-stand 北极星（路线图）的可交互原型：Stand、CC、动态、知识库等新模型的界面，由 mock 后端驱动，用播放器一步步演示。这里只放路线图；场景、设计和使用文档是正式产品的演示，由仓库里的 `web/` 提供。

给开发者的拆分（模块、依赖、每块的接口与数据、怎么算做完）在原型的知识库里：播放列表「路线图」页签最上面的「开发拆分」，原文是 [`src/demo/roadmap/docs/development.md`](src/demo/roadmap/docs/development.md)。

## 本地运行

```sh
pnpm install --frozen-lockfile
(cd ../web && pnpm install --frozen-lockfile)
pnpm demo:dev --port 5189
```

打开 <http://127.0.0.1:5189/help/demo?player=delegate&tab=roadmap>。

开发服务从同一个端口提供两边：路线图剧本由本目录回答，场景、设计和使用文档交给 `../web`。要对照别的正式前端时，用 `CC_STAND_PRODUCT_WEB_ROOT` 指定那个 `web/` 目录。

## 构建

```sh
pnpm demo:build
```

产物在 `dist-demo/`，按目录部署（知识库的依赖图按需加载，不打成单个 HTML）。构建版里非路线图的网址会转到正式产品的演示页，默认是公开站点的 `help.html`，用 `VITE_PRODUCT_DEMO_URL` 改。

## 测试

```sh
pnpm typecheck
pnpm test
```

这是原型，不随 `web/` 同步；做成的模块按开发拆分搬进 `web/`。
