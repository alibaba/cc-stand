# 在对话里填写和更新卡片

在 Stand 对话里试试「做一张聚餐排期表，周五和周六二选一，提交后让我看到自己的选择」。Stand 发布后，卡片出现在原对话。打开浮窗也能继续填写。组件无法显示时，仍能看到作者提供的文字说明。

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

## 更新原卡

用 `cc-stand ui list --stand-id "$stand_id"` 找到卡片，将回执中的实例 ID 和当前版本赋给 `id`、`version`。以下命令更新摘要和按钮文字。

```sh
cc-stand ui emit --instance-id "$id" --version "$version" --summary '周六聚餐已确认' --stdin <<'JSON'
{"version":"1.0","updateComponents":{"surfaceId":"schedule","components":[{"id":"label","component":"Text","text":"确认参加"}]}}
JSON
```

版本冲突时，用 `cc-stand ui get --instance-id "$id"` 重新读取。网络重试请从第一次请求开始指定同一个 `--operation-id` 并保持输入不变。批量发送同一张卡的消息时，每条独立生效，前面成功的更新会保留。
