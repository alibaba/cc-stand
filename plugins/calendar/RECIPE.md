# 日历（cc-stand 官方插件）

## 概览
连接你的钉钉主日历，在控制台提供独立的月历与当日日程视图，同时支持日程开始前动态触发 Stand 与受控建会/改期。

## 你会看到什么
- 导航栏出现「日历」入口（路由 /plugins/calendar），按月历展示你的钉钉主日历日程。
- 支持查看当日日程、新建日程（可选自动附带钉钉视频会议）、改时间与取消日程。

## 触发器与动作（CC 联动）
- 触发器 calendar:before_event：在日程开始前指定分钟数（默认 30 分钟，支持 title_keywords 过滤）触发 Stand 准备材料；日程改期后，旧时间点自动失效、新时间窗口重新触发。
- 触发器 calendar:after_event：在日程结束后指定分钟数（默认 5 分钟，支持 title_keywords 过滤）触发 Stand 整理纪要和待办；CC 建立之前就结束的日程不触发。
- 动作 calendar:event_create / calendar:event_update / calendar:event_delete：Stand 在 CC 边界允许的前提下，可通过 cc-stand plugin act 受控创建、调整时间或取消日程。

## 权限与数据边界
- calendar.read（只读）：读取你的主日历日程列表与详情。
- calendar.write（对外写入）：创建、修改或取消主日历日程。
- 持久化目录：plugin-data/calendar/，不读写主库 state.db，不接触平台登录凭据。

## 验收清单
1. 安装并授权后，导航出现「日历」页签，月历与当日日程实时同步钉钉。
2. 新建日程、改时间或取消日程后，钉钉主日历同步更新。
3. 给日程改期后，calendar:before_event 触发器按新开始时间重新计算，不会重复沿用旧时间。
