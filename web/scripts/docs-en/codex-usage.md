# Codex usage

Inspect token counts reported for cc-stand tasks handled by Codex App Server. Desktop IPC and activity in other clients are outside this report.

## Read the totals {#汇总与单次记录}

Open Usage (用量), choose Codex and select the configured instance. Filter by subscription and choose today, 7 days or 30 days. Days follow Beijing time. Expand a recent run to see its model calls, retries and delegated work.

Add input and output once. Cached reads are already part of input, and reasoning tokens are part of output.

## Understand missing data {#未提供与不完整}

Zero means the provider reported zero. A missing field means the provider did not supply it. Interrupted runs can have partial counts. If the view stays empty, verify that the task used App Server after usage tracking was enabled.

## Query the local API {#只读-api}

Request `GET /api/usage?days=7` from the running server for a week of totals and recent runs. Add `subscription_id` to filter the results.
