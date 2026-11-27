# Rich Media Memory Design

## 2026-09-15 平台插件边界

富媒体读取与搜索通过 Resources/ResourceSearch 可选接口。Proxy 继承当前订阅实例和账号；独立调用可显式选 platform/account。v2 缓存键包含实例、账号、订阅、引用及 full/字符预算，原子写入；旧无账号 standalone 缓存不再回填。

详细接口与失败不变量见 [插件设计](platform-plugin-design.md)。


> 状态：MVP 设计。本文约束 dream/nightly review 与 proxy on-demand
> 读取钉钉文档、AI 听记等富媒体正文的实现边界。

## 背景

cc-stand 的消息仓库原先主要保存文本和图片 `mediaId`。dream 巩固记忆时只把
`Message.Content` 压缩进 prompt，因此钉钉文档、AI 听记/闪记等分享卡片只能作为
普通文本出现，无法让 memory agent 学到正文。

## 目标

- 消息同步阶段只识别富媒体引用，不读取正文，不阻塞 cursor。
- dream/nightly review 按需读取文档/听记正文，并按预算加入 memory prompt。
- proxy agent 普通回复时可通过 `cc-stand rich ...` 主动读取正文再决策。
- DWS 调用集中在 cc-stand 后端，agent 不直接调用 `dws`、MCP 或 WebFetch。

## 数据模型

`platform/dingtalkdws.Message` 增加 `RichRefs []RichRef`。`RichRef` 是消息内局部
引用，`id` 形如 `doc_1`、`minutes_1`，消息引用由
`subscription_id + message_id + ref_id` 定位。未分享到消息的独立资源直接使用
其 DWS 稳定标识定位：听记使用 `taskUuid`，文档使用 `nodeId` 或 URL。

正文不写入 `messages/*.json` 或 archive raw JSONL，只缓存到：

```text
runtime.data_dir/rich/dingtalkdws/<subscription_id>/<hash>.json
runtime.data_dir/rich/dingtalkdws/_standalone/<hash>.json
```

cache key 基于 `kind + node_id + minutes_id + url`。缓存明文存储，与现有本地消息、
memory、dream report 属于同一 data_dir 隐私边界。

## 读取链路

MVP 只完整支持两类：

- `doc`: `dws doc read --node <node|url> --content-format markdown --format json`
- `minutes`: `dws minutes get summary|todos|transcription --id <taskUuid> --format json`

搜索候选时不使用已废弃的 `dws doc search`。文档候选统一走
`dws drive search --query <query> --extensions adoc --target all --format json`，
再对返回的文档节点调用 `dws doc read`。

`dws` 二进制复用 `dingconfig.PlatformConfig["dingtalkdws"].options.dws_bin`。实现不做
硬编码路径探测、不自动安装 DWS。DWS 不可用、未登录、无权限或 ID 缺失时返回可见错误。
读取已有订阅中的引用时必须使用 `subscription.source.profile`：primary 空标签先由多
profile adapter 稳定解析为 primary，额外组织直接使用消息所属 profile。禁止依赖 DWS
current profile 读取跨组织文档或听记。

CLI/API:

```bash
cc-stand rich list
cc-stand rich read <handle> [--refresh] [--full] [--format json]
cc-stand rich list --item <item_id>                         # 显式诊断兼容
cc-stand rich read --item <item_id> <handle>                # 显式诊断兼容
cc-stand rich read --subscription <sub_id> --message <message_id> <ref_id>
cc-stand rich read --minutes-id <taskUuid> [--refresh] [--full] [--format json]
cc-stand rich read --doc-node <nodeId-or-url> [--refresh] [--format json]
cc-stand rich search --format json doc|minutes "<query>" --limit N
```

正常 Proxy 通过订阅级 Turn Context 解析当前 Round，只看到 item 内唯一 handle（如 `msg2_doc_1`）和
`cc-stand rich read <handle>`，text/JSON 成功与失败输出都不得包含内部 item ID 或 revision。显式
`--item` 诊断形式保留带 item 的兼容 hint。`rich search` 只返回候选，不自动
读取 Top 1；候选选定后可将返回的 `minutes_id` 或 `node_id` 直接交给 `rich read`，不要求
资源曾经出现在消息中。直接读取与 search 一样使用默认 DWS profile，缓存写入
`rich/dingtalkdws/_standalone/`。dream 自动流程不做 search。

`rich search` 的 flag 可放在位置参数前后，供人使用时默认文本输出保持兼容，agent 应显式使用
`--format json`。搜索结果必须可继续读取：听记候选必须包含 `taskUuid` 或可提取该 ID 的听记
URL，文档候选必须包含 `nodeId` 或可提取节点 ID 的文档 URL。同批存在有效候选时忽略缺少定位键
的异常项；如果 DWS 只返回有标题但无定位键的候选，则明确报告字段契约错误，不把标题当成可读
资源，也不回退到订阅 history 或 poll 查找消息 ID。URL fallback 只接受 HTTP(S) 的钉钉文档域名、
听记域名或 `dingtalk` 听记 deep link；外域或非法协议 URL 即使路径形如 `/nodes/<id>` 也不能产生定位键。flag 缺值、
未知 flag、非法 `format` 或非正整数 `limit` 必须在请求内部 API 前明确报错。

## Dream 策略

dream 读取当天消息后，对 `RichRefs` 做 best-effort enrichment：

- 单 ref 摘录预算约 5k 字符。
- 单日富媒体总摘录预算约 60k 字符。
- 听记默认 summary + todos + 短 transcription；`--full` 只给手动读取使用。
- 读取失败不让 dream 失败，只把失败上下文写进 prompt / report。

基础消息 prompt 和 history 只展示轻量富媒体引用，不自动内联正文。

## 不变量

- execution agent 不直接调用 DWS；proxy agent 也必须通过 `cc-stand rich`。
- search 返回的每个候选都必须能由其 `minutes_id`、`node_id` 或规范 URL 直接交给 read。
- 订阅内富内容读取只使用该订阅所属的单一 profile。
- 图片继续走 `Attachments` / `download-media` 路径，文档/听记不复用图片附件模型。
- 正文不写入日志；日志只记录 kind/ref/message/error 分类。
- MVP 不做文档内链接递归抓取，不做 doc export/download fallback，不做 Web 专门 UI。

## 测试

真实 DWS E2E 通过环境变量显式开启，不进入默认 CI；fake DWS 覆盖 resolver、cache、
CLI/API、dream prompt 和失败降级。
