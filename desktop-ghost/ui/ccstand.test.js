// Unit tests for the pure logic in ccstand.js.
// Run with: node --test ui/   (or `npm test`)
//
// These cover the two pieces of non-trivial derivation logic that are easy to
// get subtly wrong and hard to eyeball in the running app:
//   * matchSubscription — conversation-title <-> subscription-name fuzzy match,
//     including the parenthesized-alias path (e.g. "花名(nickname)").
//   * chainSteps — turning a raw cc-stand event stream into ghost-bar timeline
//     steps, including tool labelling and the trailing text+result de-dup.
// Also spot-checks isActionable / isLive / itemStatusLabel status gates.

import { test } from "node:test";
import assert from "node:assert/strict";
import {
  matchSubscription,
  chainSteps,
  isActionable,
  isLive,
  itemStatusLabel,
} from "./ccstand.js";

test("matchSubscription: exact normalized match", () => {
  assert.equal(matchSubscription("数据网关小组", ["数据网关小组"]), "数据网关小组");
});

test("matchSubscription: substring either direction", () => {
  // subscription name is contained in the conversation title
  assert.equal(matchSubscription("【数据网关小组】日常", ["数据网关小组"]), "数据网关小组");
  // conversation title is contained in the subscription name
  assert.equal(matchSubscription("网关", ["数据网关小组"]), "数据网关小组");
});

test("matchSubscription: punctuation and spaces are ignored", () => {
  assert.equal(
    matchSubscription("数据 - 网关 : 小组", ["数据网关小组"]),
    "数据网关小组",
  );
});

test("matchSubscription: parenthesized alias matches subscription", () => {
  // conversation title carries a nickname in parens; that inner token should
  // match a subscription named after the nickname.
  assert.equal(
    matchSubscription("徐大丁(dading)", ["dading"]),
    "dading",
  );
});

test("matchSubscription: no match returns null", () => {
  assert.equal(matchSubscription("完全无关的会话", ["数据网关小组"]), null);
  assert.equal(matchSubscription("", ["数据网关小组"]), null);
});

test("chainSteps: empty / falsy input", () => {
  assert.deepEqual(chainSteps([]), []);
  assert.deepEqual(chainSteps(null), []);
});

test("chainSteps: bash tool is labelled and command compacted", () => {
  const steps = chainSteps([
    { role: "proxy", tool_name: "bash", raw_tool_input: { command: "/usr/local/bin/cc-stand reply --draft 42" } },
  ]);
  assert.equal(steps.length, 1);
  assert.equal(steps[0].type, "tool");
  assert.equal(steps[0].label, "运行命令");
  assert.equal(steps[0].detail, "cc-stand reply");
});

test("chainSteps: read tool surfaces the file path", () => {
  const steps = chainSteps([
    { role: "proxy", tool_name: "read_file", raw_tool_input: { path: "/tmp/foo.md" } },
  ]);
  assert.equal(steps[0].label, "读取文件");
  assert.equal(steps[0].detail, "/tmp/foo.md");
});

test("chainSteps: non-proxy / unrelated events are skipped", () => {
  const steps = chainSteps([
    { role: "user", type: "text", content: "hi" },
    { role: "proxy", type: "text", content: "working on it" },
  ]);
  assert.equal(steps.length, 1);
  assert.equal(steps[0].type, "text");
  assert.equal(steps[0].detail, "working on it");
});

test("chainSteps: trailing text+result pair is de-duplicated", () => {
  const steps = chainSteps([
    { role: "proxy", type: "text", content: "here is the reply" },
    { role: "proxy", type: "result", content: "here is the reply" },
  ]);
  // the redundant text step just before the final result is dropped
  assert.equal(steps.length, 1);
  assert.equal(steps[0].type, "result");
});

test("isActionable gate", () => {
  assert.equal(isActionable({ status: "draft", reply_draft: "hi" }), true);
  assert.equal(isActionable({ status: "pending_reply", reply_draft: "hi" }), true);
  // sent already
  assert.equal(isActionable({ status: "draft", reply_draft: "hi", sent_at: "2026-01-01" }), false);
  // no draft body
  assert.equal(isActionable({ status: "draft", reply_draft: "" }), false);
  // wrong status
  assert.equal(isActionable({ status: "processing", reply_draft: "hi" }), false);
  assert.equal(isActionable(null), false);
});

test("isLive keeps in-flight, drops sent", () => {
  assert.equal(isLive({ status: "processing" }), true);
  assert.equal(isLive({ status: "failed" }), true);
  assert.equal(isLive({ status: "draft", sent_at: "2026-01-01" }), false);
  assert.equal(isLive({ status: "done" }), false);
});

test("itemStatusLabel", () => {
  assert.equal(itemStatusLabel(null), "无待处理");
  assert.equal(itemStatusLabel({ sent_at: "2026-01-01" }), "已发送");
  assert.equal(itemStatusLabel({ status: "draft" }), "草稿待审批");
  assert.equal(itemStatusLabel({ status: "pending_reply" }), "待回复");
  assert.equal(itemStatusLabel({ status: "processing" }), "生成中…");
  assert.equal(itemStatusLabel({ status: "failed" }), "生成失败");
});
