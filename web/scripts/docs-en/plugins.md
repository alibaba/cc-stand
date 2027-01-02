# Agents and plugins

Connect an agent to a messaging account or use an event from a calendar or task list to trigger a Stand.

The v4.0.0 release includes only DingTalk DWS. Build from `main` to also connect Feishu, Slack, Gmail, LinkedIn or personal WeChat accounts.

## Types, instances and accounts {#类型实例与账号}

A type selects the protocol. An instance names a connection. The subscription selects that instance with `platform` and selects its account with `source.profile`. Use separate names for separate connections so a change of identity does not mix their histories.

DingTalk DWS remains the default. To use another connector, set `platforms.<name>.type` and configure its `options` below. Keep `send_policy: approval` until you have checked the account and destination.

- `slack` reads the workspace grant from `dir`. The process-wide `CC_STAND_SLACK_USER_TOKEN` overrides that grant. Avoid setting it when using multiple accounts. Slack uses the Web API by default. Set `CC_STAND_SLACK_BIN` to use the Slack CLI. File operations still use the Web API. Signing in to the CLI does not replace a personal OAuth grant.
- `lark` uses an authorized `lark-cli` profile. Set `profile` and optionally `configDir` and `binPath`.
- `gmail` requires an absolute `dir` dedicated to one mailbox. The integrating application must verify the Google OAuth grant or app password and save it through the adapter's `Install` method.

Slack OAuth and Gmail sign-in require the Go adapter APIs. Adding a platform does not sign you in. Keep tokens and app passwords out of YAML.

## Add an agent {#接入新-agent}

Choose an agent already built into cc-stand, sign in through its own CLI and select the configured instance in your subscription. See the setup guides for [Pi](./pi.md) and [QwenWork](./qwenwork.md). A new agent adapter is a Go package that requires registration and a rebuild.

## Optional LinkedIn and personal WeChat connectors {#可选的-linkedin-和个人微信}

Check platform terms, account authorization and message privacy before enabling either connector. Start with `send_policy: approval` and an isolated conversation.

- `linkedin` uses a session hosted by Unipile. Set `options.account_id` and a private `options.config_dir` containing `linkedin-key.secret`. Use your member ID as `source.profile` and an existing chat ID as `source.conversation_id`.
- `wechat` reads a local push queue through a separately installed, unofficial `wechat-cli`. Set `options.profile` to the CLI profile and `source.profile` to the receiver account. The queue has limited retention. Review public callback access before enabling media uploads.

See the [setup and removal guide](../OPTIONAL_CONNECTORS_LINKEDIN_WECHAT.md) for configuration examples and limits.

## Event triggers in 4.0 {#40-用户级插件触发器}

A user plugin lives under `<data_dir>/plugins/<id>/`. Calendar rules can fire before an event starts or after it ends. Task rules can fire near a due date or after it passes. Open the plugin's trigger configuration to inspect why a rule did not fire.

### Track a promise as a to-do {#把答应的事记成待办}

Sign in to DingTalk and keep cc-stand running. In this example your Stand is called Xiaolan. The official To-dos plugin reads your DingTalk tasks to check deadlines. Creating or completing a task writes to DingTalk.

1. In **Plugins**, install and enable **To-dos**. Allow Xiaolan under **哪些 Stand 能用**. Open **配置触发器 CC**, select **待办快到期时** (due soon), set the lead time to **10 minutes** and choose Xiaolan. Enter “Just tell me what's due and when.” Select **添加规则** (add rule).
2. In the registration chat, open the CC handling your request. Under **边界** (boundaries), allow **待办** and set outbound actions to **请求批准** (ask for approval). Save. A promise alone does not create a task. Enter “Add a personal task to submit the application by Friday at 17:00. Don't reply to Xiaoman.” Select **交给 Stand**.
3. Check that the action plan only creates a task for you, with the right title and deadline. **整组忽略** discards the plan without writing. If you choose **批准并执行**, check **待办 → 待完成** for the new task.
4. From 16:50 on Friday, a check that finds the task still open triggers Xiaolan. In global **动态** (Activity), expand the **插件触发** entry and check the status, title and deadline under **触发内容**. Submit the application yourself, then tick the task and verify it under **已完成** (completed).

The ten-minute window controls when Stand checks in. DingTalk's own reminder has a separate setting.

### Check the reminder after rescheduling {#改期后核对日程提醒}

Sign in to DingTalk and keep cc-stand running. In **Plugins**, install and enable **Calendar** and allow Xiaolan under **哪些 Stand 能用**. The trigger reads your primary DingTalk calendar. Creating or rescheduling an event writes directly to that calendar.

1. In **Calendar**, set up “Write project description” for Thursday, 19:00–20:00, in the reading room. All-day events are skipped.
2. Open **配置触发器 CC** for Calendar. Select **日程开始前** (before the event), set the lead time to **10 minutes**, and enter “project description” as the title keyword. Choose Xiaolan and enter “Tell me the start time and location from this event.” Select **添加规则** and verify the condition and Stand in the list.
3. To move the event back an hour, edit it **before 18:50**, change the time to 20:00–21:00 and choose **保存修改** (save changes). Check the new time on the original event.
4. The old 18:50 window no longer applies. Once a check picks up the event from 19:50, expand the **插件触发** entry in global **动态**. Compare the title, time and location under **触发内容** with Xiaolan's answer. It should say 20:00 in the reading room.

If there is no entry, check the rule status and title keyword under **配置触发器 CC**. Missing the entire 19:50–20:00 window means no late trigger.

### Custom script triggers {#自定义脚本触发器}

Review the commands in `plugin.yaml` before installing a script plugin. They run with your local user permissions.
