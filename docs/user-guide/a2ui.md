# 在对话里填写和更新卡片

在 Stand 对话里试试「做一张聚餐排期表，周五和周六二选一，提交后让我看到自己的选择」。Stand 发布后，卡片出现在原对话。打开浮窗也能继续填写。组件无法显示时，仍能看到作者提供的文字说明。

## 最小化与全屏

点卡片右上角的减号，卡片会收成输入框上方的一个标签。多张卡片可以并排收在这一行。点标题回到原消息，也可以从标签直接全屏打开。

全屏时，独占卡片的应用会铺满窗口，右上角工具栏会自动收起。把鼠标移到右上角的短横线，或轻点短横线，即可再次显示工具栏。点减号可直接最小化，点「退出全屏」回到之前的显示方式。

切换显示方式会保留正在填写的内容和应用进度。刷新页面后，应用能否恢复进度取决于它保存了哪些数据。

## 填写后能找回什么

- **还没提交**。同一客户端刷新后可以续填，点「清除草稿」恢复默认值。题目变更后可以对照旧稿，按新题重新确认。隐藏输入不写入草稿。
- **已经提交**。原卡显示当时的题目、选择和提交时间。后来作者把「周六」改成「周六晚间」，旧答卷仍显示「周六」。后续处理结果可以单独更新在「最新进展」中。
- **重新开始**。一次性表单每人只能提交一次。需要重新征集时，请创建另一张表。删除实例或为所属 Stand 新开会话会清理旧卡及其答卷。

单纯编辑只改本机草稿。带有数据回传的预览、试算等操作也会将填写值交给原处理方。看到「已提交」表示服务端已收件，业务完成情况以处理方的回复为准。

## 在终端创建一张表

本人手动创建时指定 `--stand-id` 或 `--subscription-id`。在 Stand 轮次中调用时省略目标，命令从当前轮次获取所属对话。保留 `cc-stand ui` 的终端界面，用 `cc-stand ui catalog` 查看组件和示例。

```sh
cc-stand ui emit --stand-id "$stand_id" --summary '聚餐排期' --submit-actions confirm --stdin <<'JSON'
{
  "version": "1.0",
  "createSurface": {
    "surfaceId": "schedule", "catalogId": "cc-stand",
    "sendDataModel": true, "dataModel": {"days": []},
    "components": [
      {"id": "root", "component": "Column", "children": ["day", "ok"]},
      {"id": "day", "component": "ChoicePicker", "label": "哪天方便？",
       "variant": "mutuallyExclusive", "value": {"@path": "/days"},
       "options": [{"label": "周五", "value": "fri"}, {"label": "周六", "value": "sat"}]},
      {"id": "ok", "component": "Button", "child": "label", "action": {"event": {"name": "confirm"}}},
      {"id": "label", "component": "Text", "text": "提交"}
    ]
  }
}
JSON
```

`surfaceId` 是作者为卡片取的名字。创建回执中的 `instance_id` 标识本次创建，`version` 是当前版本。`--submit-actions` 指定哪些按钮结束填写，要求 `sendDataModel: true`。进度或可反复操作的卡片省略该选项。

## 内嵌 HTML 应用

试试让 Stand「做一个可以点击加分的 HTML 计分器，直接放进对话」。也可在终端发布下面的卡片。点击 +1 只改变沙箱中的数字，刷新后从 0 开始，不会发消息给 Stand。

```sh
cc-stand ui emit --stand-id "$stand_id" --summary '计分器' --stdin <<'JSON'
{
  "version": "1.0",
  "createSurface": {
    "surfaceId": "score",
    "catalogId": "cc-stand",
    "components": [
      {
        "id": "root",
        "component": "McpApp",
        "@catalogId": "https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json",
        "title": "Score",
        "htmlContent": "<!doctype html><meta charset=utf-8><style>button{font:24px system-ui;padding:12px 24px}</style><button>+1</button> <output>0</output><script>const out=document.querySelector('output');document.querySelector('button').onclick=()=>out.value=Number(out.value)+1</script>"
      }
    ]
  }
}
JSON
```

- 应用可以与原生控件放在同一个 Column 里。需要续填时，用 `data.paths` 将应用字段与原生输入框绑定，并用表单的提交按钮交卷。参见 [McpApp 的数据同步协议](https://a2ui.org/guides/mcp-apps-in-a2ui/)。
- 沙箱允许脚本运行，不能读取控制台、Cookie 或本地存储，也不授予工具权限。若要访问外部服务，在组件的 `csp.connectDomains` 和 `csp.resourceDomains` 中按需填入同一来源，如 `["http://127.0.0.1:14321"]`。核对地址后点「运行应用」。这里的回环地址指打开控制台的电脑。
- 只有自包含应用可分享。受邀人确认后才会运行，能查看完整 HTML 和脚本，请勿放入密钥或私人数据。分享时只能绑定可见的输入字段，修改应用前先撤销邀请。

## 更新原卡

用 `cc-stand ui list --stand-id "$stand_id"` 找到卡片，将回执中的实例 ID 和当前版本赋给 `id`、`version`。以下命令更新摘要和按钮文字。

```sh
cc-stand ui emit --instance-id "$id" --version "$version" --summary '周六聚餐已确认' --stdin <<'JSON'
{"version":"1.0","updateComponents":{"surfaceId":"schedule","components":[{"id":"label","component":"Text","text":"确认参加"}]}}
JSON
```

版本冲突时，用 `cc-stand ui get --instance-id "$id"` 重新读取。网络重试请从第一次请求开始指定同一个 `--operation-id` 并保持输入不变。批量发送同一张卡的消息时，每条独立生效，前面成功的更新会保留。

## 分享一张卡片

1. 分享人按[部署指南](./deployment.md#a2ui-分享端口)开启独立端口。双方在电脑上运行支持此功能的 cc-stand。
2. 在原卡点「分享」。框内上方是可编辑的邀请语，默认使用卡片标题，下方是只读链接。首次点「复制邀请」时链接才生效。清空邀请语可只复制链接。编辑仅对这次分享生效，原卡标题和已有链接不变。
3. 持有链接且能访问分享地址的人都可以参与。请核对公开内容，勿把他人的回答写入共享摘要或后续公共更新。邀请不验证钉钉身份。
4. 在原卡点「撤销邀请」，该链接和所有转发副本同时失效，已收答卷保留。再次分享会生成新邀请。

使用 CLI 时先预览，再提交刚确认的版本和全部公开路径。下面以排期表第 1 版为例。

```sh
cc-stand ui share --instance-id "$id"
cc-stand ui share --instance-id "$id" --version 1 --public-paths '["/days"]'
cc-stand ui unshare --instance-id "$id"
```

## 收到邀请

- **已在 cc-stand 里收到消息**。打开对话，卡片会在消息内加载。核对来源后填写。在卡片右上角的「更多」中可以单独打开、复制邀请或退出共享。退出后会停止同步。
- **在电脑钉钉里打开**。点击「已有客户端，打开邀请」。没有客户端时先下载安装，再回到原链接。引导页不展示表单。若系统没有唤起客户端，请复制完整链接，包括 `#` 后的内容，粘贴到任意对话的输入框，点「打开邀请」。无需发送消息。
- **作答后**。「转发这张表」仍向原分享人交卷。「我也发起一个」可从空白排期表开始，自己选择接收答卷的 Stand 或订阅。

请用原客户端回看自己的提交。参与身份保存在本机，清除站点数据、换设备或换发邀请后，可能被当作新参与者。撤销不会远程擦除已保存的草稿。
