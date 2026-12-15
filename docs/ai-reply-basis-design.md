# 回复草稿的 AI 生成依据

Agent 按是否有助于人工审核决定是否附带依据，无需配置开关。每条 reply action 上保存可选的 `review_basis` Markdown；工作台在客户正文上方只读显示。依据由同一轮 Agent 根据实际读取的材料生成，包括判断摘要、来源和未确认点，不要求隐藏思维链。

## 不变量与归属

- bridge 拥有存储、校验、审批与发送；CLI 仅传递，Web 仅展示。无新审批状态、配置、数据表或补生成模型调用。
- Engine 的回复入口使用固定 `reviewBasis ReviewBasis` 参数；无依据的调用显式传空字符串，不使用可变 options 或包装结构体。
- `review_basis` 每条 reply 独立，可缺省/null/空白；归一化后至多 1000 字符（Unicode 码点），非 reply 不允许非空依据。超限/非法类型/非法编码整次拒绝，不能截断。
- 使用具名字符串 `ReviewBasis` 的字段级 JSON 解码校验，集中拒绝原始无效 UTF-8 和孤立 surrogate。所有 CLI/API/Store JSON 解码自动复用；UTF-16 stdin 转码也先拒绝孤立 surrogate，避免转码阶段丢失原始错误；不在嵌入的 ActionRequest 上实现 UnmarshalJSON，避免吞掉 Action 内部字段及破坏严格未知字段拒绝。
- 完整计划与提交哈希包含非空依据；空字段 omitempty 保留旧哈希。外发内容身份显式剔除依据，变更依据不能绕过 continuation/已发送内容去重。
- 编辑只改 content，依据及历史沿现有 clone/CAS 路径保留；不新增失效警告或同步要求。批准仍只发送 content，私有依据不拼入 ReplyDraft、平台消息、回显或跨订阅摘要。
- 依据是 Agent 提供的说明，不代表来源已被系统核验。Web 只允许手动点击 HTTP(S) 来源，图片显示 alt 文本，禁原始 HTML 和本地资源读取。

## 兼容与失败

旧草稿无字段不显示区域，不补生成、不阻断发送。新 CLI/server/Web 需一起使用。旧二进制回写新记录可能丢失新字段；不承诺无损降级。存储/审批失败复用现有状态机和未知投递语义。

## 验证分层

L1 覆盖解析、哈希、重启、编辑、批准、去重、API/CLI 与安全渲染。测试使用合成材料和 fake transport；`bridge/testdata/proxy_scenarios/review_basis.json` 是确定性测试夹具。
L2 需要生产 adapter + 相同合成场景，必须先证明文件/命令/网络隔离，不能把 fake PATH 当隔离。
L3 需额外真实外发授权。L2 模型回放和 L3 真实外发尚未完成，不能把工程测试通过描述为模型事实正确或真实平台验收。

## 生成与展示

采用自然的技术核实说明：按内容自然表达发现和依据，再按需用段落、列表、代码和真实来源支撑。不固定设置“判断依据／来源／未确认”栏目；只有影响判断的实际缺口才自然说明，不机械追加保留意见。依据仍为自由 Markdown 字符串，不增加结构化子字段。本机代码链接显示文件名及路径/行号定位文本，不自动读取或打开文件；HTTP(S) 链接仍可手动点击。仓库夹具使用明确标注的合成材料。

生成依据没有固定开头：“查到了”等仅是表达示例，不要求复用。网页来源支持 Markdown 链接、裸 HTTP(S) 地址，点击在新标签页打开；URL 的查询参数和章节锚点原样保留。

已发送回复及其依据保持不变。同正文 continuation 最终提交仅沿用原地收尾规则，忽略后续不同依据，不替换计划、不迁移投递记录。新正文回复独立携带新依据。原发送的回执查询、超时核实、消息绑定及撤回身份保持不变。提示词仍为两条规则和一个 act JSON 示例。

## 工程验证（2026-10-26）

合并 main `bfbc943` 后，以下 L1 检查通过：

- `make test-boundary-ci`、`make test-unit-ci`、`make test-integration-ci`。
- 经 `scripts/test-cc-stand-isolated.sh` 执行 `go test -race ./bridge ./cmd/cc-stand -run 'ReviewBasis|DirectTurn.*(Same|Identical|Continuation)|ReconcileUnconfirmedDeliveries|Receipt|Recall' -count=1`。
- `cd web && NODE_OPTIONS=--no-experimental-webstorage npm test`：306 项组件测试、12 项脚本检查；`npm run build` 通过。

覆盖字段校验、旧请求兼容、独立回复依据、持久化/归档、手动编辑保留依据、审批只发送正文、同正文收尾保留原依据及原投递身份，以及 Markdown 链接与安全渲染。Windows 仅验证示例文本和 JSON literal 还原，未执行真实 Windows 进程。

最初沙箱运行因本机测试端口不可监听而失败；允许临时端口后重跑通过。Node 25 测试需关闭实验性 Web Storage。真实模型是否遵循提示词、是否提供相关且正确的依据仍待 L2 验证。

按需提示词及 1000 字符上限调整后，定向 `go test ./bridge ./cmd/cc-stand -run 'ReviewBasis|BuildSystemMessage|ActStdinExample|ReplyStdinExample' -count=1` 通过（经隔离测试 shim）。覆盖 ASCII、中文、emoji、组合字符的码点计数及 1000/1001 边界，CLI/API 限制一致。未额外运行真实模型回放。
