# Personal assistant or group bot?

Choose a setup based on whom colleagues address and who should approve the response.

## Compare the options {#同一句话三种接入方式}

- **Personal assistant** — Colleagues message you directly. [Connect your DingTalk account](./dingtalk-personal-assistant.md) and review drafts before sending.
- **Group bot** — Everyone addresses a shared assistant. Configure a DingTalk app bot, its permissions and message delivery.
- **OpenClaw Gateway** — Use a self-hosted gateway to route conversations across channels. Configure each channel's plugin and permissions.

## Use your existing OpenClaw Gateway {#已有-openclaw怎样和-cc-stand-一起用}

Use release 2026.9.2 or later for both the OpenClaw CLI and the running Gateway. Test a question in OpenClaw first. Select OpenClaw as the subscription proxy in cc-stand. Confirm the CLI path and agent, then test with [Request approval](./configuration.md#发送策略) in a single conversation.
