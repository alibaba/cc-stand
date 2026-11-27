import assert from "node:assert/strict";
import { mkdtempSync, readFileSync, rmSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";
import { spawnSync } from "node:child_process";
import { EventEmitter } from "node:events";
import test from "node:test";

async function loadSubject() {
  try {
    return await import("./fetch-telemetry-stats.mjs");
  } catch (error) {
    if (error && error.code === "ERR_MODULE_NOT_FOUND") return {};
    throw error;
  }
}

const FIXED_NOW = new Date("2026-07-25T12:34:56Z");
const COLLECTION_START = "2026-07-21T00:00:00.000Z";
const DEFAULT_NOT_BEFORE = "2026-07-21T03:58:07.000Z";

function fakeRequestTransport(responses) {
  let calls = 0;
  const request = (_options, callback) => {
    const outgoing = new EventEmitter();
    outgoing.destroy = (error) => outgoing.emit("error", error);
    outgoing.end = () => queueMicrotask(() => {
      const fixture = responses[calls++] ?? responses.at(-1);
      const response = new EventEmitter();
      response.statusCode = fixture.statusCode ?? 200;
      response.headers = fixture.headers ?? {};
      callback(response);
      response.emit("data", Buffer.from(JSON.stringify(fixture.body ?? [])));
      response.emit("end");
    });
    return outgoing;
  };
  request.callCount = () => calls;
  return request;
}

test("SLS transport retries an incomplete response and returns only the complete aggregate", async () => {
  const { createRequestLogs } = await loadSubject();
  assert.equal(typeof createRequestLogs, "function");
  const requestImpl = fakeRequestTransport([
    { headers: { "x-log-progress": ["Incomplete"] }, body: [{ total_events: "1" }] },
    { headers: { "x-log-progress": "Complete" }, body: [{ total_events: "2" }] },
  ]);
  const requestLogs = createRequestLogs({
    endpoint: "fixture.log.aliyuncs.com",
    logstore: "fixture-store",
    accessKeyId: "fixture-id",
    accessKeySecret: "fixture-secret",
    requestImpl,
  });

  const rows = await requestLogs({ from: 1, to: 2, query: "* | select count(*)", line: 1 });

  assert.deepEqual(rows, [{ total_events: "2" }]);
  assert.equal(requestImpl.callCount(), 2);
});

test("SLS transport rejects after three incomplete response headers", async () => {
  const { createRequestLogs } = await loadSubject();
  const requestImpl = fakeRequestTransport([
    { headers: { "X-Log-Progress": ["Incomplete"] }, body: [{ private: "do-not-publish" }] },
  ]);
  const requestLogs = createRequestLogs({
    endpoint: "fixture.log.aliyuncs.com",
    logstore: "fixture-store",
    accessKeyId: "fixture-id",
    accessKeySecret: "fixture-secret",
    requestImpl,
  });

  await assert.rejects(
    requestLogs({ from: 1, to: 2, query: "* | select count(*)", line: 1 }),
    /SLS query remained incomplete after 3 attempts; retry the telemetry refresh/,
  );
  assert.equal(requestImpl.callCount(), 3);
});

test("SLS queries keep legacy usage while isolating anonymous non-CI device metrics", async () => {
  const { buildQueryPlan } = await loadSubject();
  assert.equal(typeof buildQueryPlan, "function");

  const plan = buildQueryPlan({
    now: FIXED_NOW,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt: new Date(COLLECTION_START),
    trendDays: 30,
  });

  for (const event of [
    "npx_run",
    "binary_download_success",
    "launcher_start",
    "binary_install_success",
    "binary_update_success",
  ]) {
    assert.match(plan.queries.totals, new RegExp(`event = '${event}'`));
    assert.match(plan.queries.daily, new RegExp(`event = '${event}'`));
  }
  assert.match(plan.queries.daily, /from_unixtime\(__time__, 'UTC'\)/);
  assert.match(plan.queries.activeDevices, /approx_distinct\(client_id\)/);
  assert.match(plan.queries.activeDevices, /client_id[^\n]+<> ''/);
  assert.match(plan.queries.activeDevices, /environment[^\n]+<> 'ci'/);
  assert.match(plan.queries.activeDevices, /launcher_start/);
  assert.match(plan.queries.activeDevices, /binary_install_success/);
  assert.match(plan.queries.activeDevices, /binary_update_success/);
  assert.doesNotMatch(plan.queries.activeDevices, /npx_run|binary_download_success|\bip\b|remote_addr/i);
  assert.match(plan.queries.totals, /first_installs/);
  assert.match(plan.queries.totals, /updates/);
  assert.match(plan.queries.totals, /first_launches/);
  assert.match(plan.queries.totals, /repeat_launches/);
  assert.match(plan.queries.collectionStart, /min\(__time__\)/);
  assert.match(plan.queries.collectionStart, /client_id[^\n]+<> ''/);
  assert.match(plan.queries.collectionStart, /environment[^\n]+<> 'ci'/);

  assert.equal(plan.windows.todayFrom, Date.parse("2026-07-25T00:00:00Z") / 1000);
  assert.equal(plan.windows.rolling7From, Date.parse("2026-07-21T00:00:00Z") / 1000);
  assert.equal(plan.windows.rolling30From, Date.parse("2026-07-21T00:00:00Z") / 1000);
  assert.equal(plan.completeUtcDays, 4);
});

test("data shaping preserves legacy snapshot fields and adds lifecycle and DAU series", async () => {
  const { buildQueryPlan, shapeTelemetrySnapshot } = await loadSubject();
  assert.equal(typeof buildQueryPlan, "function");
  assert.equal(typeof shapeTelemetrySnapshot, "function");

  const plan = buildQueryPlan({
    now: FIXED_NOW,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt: new Date(COLLECTION_START),
    trendDays: 5,
  });
  const snapshot = shapeTelemetrySnapshot({
    plan,
    project: "fixture-project",
    logstore: "fixture-store",
    updatedAt: new Date("2026-07-25T12:35:00Z"),
    raw: {
      totals: [{
        total_events: "35",
        npx_runs: "11",
        binary_downloads: "7",
        launcher_starts: "9",
        first_installs: "3",
        updates: "5",
        first_launches: "4",
        repeat_launches: "5",
      }],
      platforms: [{ platform: "darwin", total_events: "20", npx_runs: "6", binary_downloads: "4" }],
      daily: [
        { day: "2026-07-21", total_events: "2", npx_runs: "1", binary_downloads: "1", dau: "2" },
        { day: "2026-07-23", total_events: "6", npx_runs: "2", binary_downloads: "1", dau: "4" },
        { day: "2026-07-25", total_events: "8", npx_runs: "2", binary_downloads: "1", dau: "6" },
      ],
      activeDevices: [{ current_dau: "6", active_devices_7d: "8", active_devices_30d: "8" }],
      collectionStart: [{ collection_started_at: COLLECTION_START }],
    },
  });

  assert.equal(snapshot.available, true);
  assert.equal(snapshot.project, "fixture-project");
  assert.equal(snapshot.logstore, "fixture-store");
  assert.equal(snapshot.from, "2026-01-01T00:00:00.000Z");
  assert.equal(snapshot.to, "2026-07-25T12:34:56.000Z");
  assert.equal(snapshot.updated_at, "2026-07-25T12:35:00.000Z");
  assert.equal(snapshot.trend_days, 5);
  assert.equal(snapshot.total_events, 35);
  assert.equal(snapshot.npx_runs, 11);
  assert.equal(snapshot.binary_downloads, 7);
  assert.deepEqual(snapshot.platforms, [{ platform: "darwin", total_events: 20, npx_runs: 6, binary_downloads: 4 }]);
  assert.deepEqual(snapshot.daily, [
    { day: "2026-07-21", total_events: 2, npx_runs: 1, binary_downloads: 1 },
    { day: "2026-07-22", total_events: 0, npx_runs: 0, binary_downloads: 0 },
    { day: "2026-07-23", total_events: 6, npx_runs: 2, binary_downloads: 1 },
    { day: "2026-07-24", total_events: 0, npx_runs: 0, binary_downloads: 0 },
    { day: "2026-07-25", total_events: 8, npx_runs: 2, binary_downloads: 1 },
  ]);
  assert.equal(snapshot.collection_started_at, COLLECTION_START);
  assert.equal(snapshot.complete_utc_days, 4);
  assert.equal(snapshot.current_dau, 6);
  assert.equal(snapshot.active_devices_7d, 8);
  assert.equal(snapshot.active_devices_30d, 8);
  assert.equal(snapshot.launcher_starts, 9);
  assert.equal(snapshot.first_installs, 3);
  assert.equal(snapshot.updates, 5);
  assert.equal(snapshot.lifecycle_collection_started, true);
  assert.equal(snapshot.first_launches, 4);
  assert.equal(snapshot.repeat_launches, 5);
  assert.deepEqual(snapshot.daily_dau, [
    { day: "2026-07-21", active_devices: 2 },
    { day: "2026-07-22", active_devices: 0 },
    { day: "2026-07-23", active_devices: 4 },
    { day: "2026-07-24", active_devices: 0 },
  ]);
});

test("no eligible events or a future configured bound cannot manufacture accumulated days", async () => {
  const { buildQueryPlan, shapeTelemetrySnapshot } = await loadSubject();
  assert.equal(typeof buildQueryPlan, "function");
  assert.equal(typeof shapeTelemetrySnapshot, "function");
  const plan = buildQueryPlan({
    now: FIXED_NOW,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt: new Date("2026-08-01T00:00:00Z"),
    trendDays: 5,
  });
  const snapshot = shapeTelemetrySnapshot({
    plan,
    project: "fixture-project",
    logstore: "fixture-store",
    raw: { totals: [], platforms: [], daily: [], activeDevices: [], collectionStart: [] },
  });

  assert.equal(snapshot.collection_started_at, "2026-08-01T00:00:00.000Z");
  assert.equal(snapshot.lifecycle_collection_started, false);
  assert.equal(snapshot.complete_utc_days, 0);
  assert.deepEqual(snapshot.daily_dau, []);

  const pastPlan = buildQueryPlan({
    now: FIXED_NOW,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt: new Date(COLLECTION_START),
    trendDays: 5,
  });
  const emptyPastSnapshot = shapeTelemetrySnapshot({
    plan: pastPlan,
    project: "fixture-project",
    logstore: "fixture-store",
    raw: { totals: [], platforms: [], daily: [], activeDevices: [], collectionStart: [] },
  });
  assert.equal(emptyPastSnapshot.complete_utc_days, 0);
  assert.deepEqual(emptyPastSnapshot.daily_dau, []);
});

test("future collection bound skips empty SLS windows while preserving historical queries", async () => {
  const { buildQueryPlan, fetchTelemetryStats } = await loadSubject();
  assert.equal(typeof buildQueryPlan, "function");
  assert.equal(typeof fetchTelemetryStats, "function");
  const plan = buildQueryPlan({
    now: FIXED_NOW,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt: new Date("2026-08-01T00:00:00Z"),
    trendDays: 5,
  });
  const requests = [];
  const snapshot = await fetchTelemetryStats({
    plan,
    project: "fixture-project",
    logstore: "fixture-store",
    updatedAt: FIXED_NOW,
    requestLogs(params) {
      assert.ok(params.from < params.to, `invalid SLS window ${params.from}..${params.to}`);
      requests.push(params);
      if (params.query === plan.queries.totals) return [{ total_events: "5" }];
      return [];
    },
  });

  assert.equal(snapshot.available, true);
  assert.equal(snapshot.total_events, 5);
  assert.equal(snapshot.complete_utc_days, 0);
  assert.equal(snapshot.current_dau, 0);
  assert.equal(requests.some((request) => request.query === plan.queries.totals), true);
  assert.equal(requests.some((request) => request.query === plan.queries.daily), true);
  assert.equal(requests.some((request) => request.query === plan.queries.activeDevices), false);
  assert.equal(requests.some((request) => request.query === plan.queries.collectionStart), false);
});

test("exact UTC midnight skips only the empty current-day window", async () => {
  const { buildQueryPlan, fetchTelemetryStats } = await loadSubject();
  const midnight = new Date("2026-07-25T00:00:00Z");
  const collectionStartedAt = new Date("2026-07-24T12:00:00Z");
  const plan = buildQueryPlan({
    now: midnight,
    from: new Date("2026-01-01T00:00:00Z"),
    collectionStartedAt,
    trendDays: 5,
  });
  const requests = [];
  const snapshot = await fetchTelemetryStats({
    plan,
    project: "fixture-project",
    logstore: "fixture-store",
    updatedAt: midnight,
    requestLogs(params) {
      assert.ok(params.from < params.to, `invalid SLS window ${params.from}..${params.to}`);
      requests.push(params);
      if (params.query === plan.queries.collectionStart) {
        return [{ collection_started_at: collectionStartedAt.toISOString() }];
      }
      if (params.query === plan.queries.activeDevices) return [{ active_devices: "2" }];
      return [];
    },
  });

  assert.equal(snapshot.available, true);
  assert.equal(snapshot.complete_utc_days, 0);
  assert.equal(snapshot.current_dau, 0);
  assert.equal(snapshot.active_devices_7d, 2);
  assert.equal(snapshot.active_devices_30d, 2);
  assert.equal(requests.filter((request) => request.query === plan.queries.activeDevices).length, 2);
  assert.equal(requests.some((request) => request.query === plan.queries.collectionStart), true);
});

test("CLI still degrades to an unavailable snapshot without credentials", () => {
  const dir = mkdtempSync(join(tmpdir(), "cc-stand-fetch-telemetry-test-"));
  const out = join(dir, "stats.json");
  try {
    const env = { ...process.env };
    for (const name of [
      "ALIBABA_CLOUD_ACCESS_KEY_ID",
      "ALICLOUD_ACCESS_KEY_ID",
      "ALIYUN_ACCESS_KEY_ID",
      "ALIBABA_CLOUD_ACCESS_KEY_SECRET",
      "ALICLOUD_ACCESS_KEY_SECRET",
      "ALIYUN_ACCESS_KEY_SECRET",
      "CC_STAND_TELEMETRY_ALIYUN_PROFILE",
    ]) delete env[name];
    const result = spawnSync(process.execPath, ["scripts/query-telemetry-stats.js", out], {
      cwd: new URL("..", import.meta.url),
      env,
      encoding: "utf8",
    });
    assert.equal(result.status, 0, result.stderr);
    const snapshot = JSON.parse(readFileSync(out, "utf8"));
    assert.equal(snapshot.available, false);
    assert.equal(snapshot.reason, "missing_credentials");
    assert.equal(snapshot.collection_started_at, DEFAULT_NOT_BEFORE);
    assert.deepEqual(snapshot.daily, []);
    assert.deepEqual(snapshot.daily_dau, []);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("CLI writes a safe unavailable snapshot when SLS never completes", async () => {
  const { runCli } = await loadSubject();
  const dir = mkdtempSync(join(tmpdir(), "cc-stand-fetch-telemetry-incomplete-test-"));
  const out = join(dir, "stats.json");
  const requestImpl = fakeRequestTransport([
    { headers: { "x-log-progress": ["Incomplete"] }, body: [{ private: "private-response-marker" }] },
  ]);
  try {
    const status = await runCli({
      argv: [out],
      env: {
        ALIBABA_CLOUD_ACCESS_KEY_ID: "fixture-id",
        ALIBABA_CLOUD_ACCESS_KEY_SECRET: "fixture-secret",
        CC_STAND_TELEMETRY_ENDPOINT: "fixture.log.aliyuncs.com",
      },
      requestImpl,
      maxAttempts: 2,
    });

    assert.equal(status, 0);
    const snapshot = JSON.parse(readFileSync(out, "utf8"));
    assert.equal(snapshot.available, false);
    assert.equal(snapshot.reason, "query_failed");
    assert.equal(snapshot.detail, "SLS query remained incomplete after 2 attempts; retry the telemetry refresh");
    assert.doesNotMatch(snapshot.detail, /private-response-marker|fixture-secret/);
    assert.ok(requestImpl.callCount() >= 2);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("invalid collection configuration degrades without crashing the CLI", () => {
  const dir = mkdtempSync(join(tmpdir(), "cc-stand-fetch-telemetry-invalid-test-"));
  const out = join(dir, "stats.json");
  try {
    const env = {
      ...process.env,
      CC_STAND_TELEMETRY_COLLECTION_STARTED_AT: "not-a-timestamp",
    };
    for (const name of [
      "ALIBABA_CLOUD_ACCESS_KEY_ID",
      "ALICLOUD_ACCESS_KEY_ID",
      "ALIYUN_ACCESS_KEY_ID",
      "ALIBABA_CLOUD_ACCESS_KEY_SECRET",
      "ALICLOUD_ACCESS_KEY_SECRET",
      "ALIYUN_ACCESS_KEY_SECRET",
      "CC_STAND_TELEMETRY_ALIYUN_PROFILE",
    ]) delete env[name];
    const result = spawnSync(process.execPath, ["scripts/query-telemetry-stats.js", out], {
      cwd: new URL("..", import.meta.url),
      env,
      encoding: "utf8",
    });
    assert.equal(result.status, 0, result.stderr);
    const snapshot = JSON.parse(readFileSync(out, "utf8"));
    assert.equal(snapshot.available, false);
    assert.equal(snapshot.reason, "invalid_configuration");
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});

test("invalid historical from date writes unavailable JSON instead of throwing", () => {
  const dir = mkdtempSync(join(tmpdir(), "cc-stand-fetch-telemetry-invalid-from-test-"));
  const out = join(dir, "stats.json");
  try {
    const env = {
      ...process.env,
      ALIBABA_CLOUD_ACCESS_KEY_ID: "fixture-access-key",
      ALIBABA_CLOUD_ACCESS_KEY_SECRET: "fixture-access-secret",
      CC_STAND_TELEMETRY_FROM: "not-a-timestamp",
    };
    delete env.CC_STAND_TELEMETRY_ALIYUN_PROFILE;
    const result = spawnSync(process.execPath, ["scripts/query-telemetry-stats.js", out], {
      cwd: new URL("..", import.meta.url),
      env,
      encoding: "utf8",
    });
    assert.equal(result.status, 0, result.stderr);
    const snapshot = JSON.parse(readFileSync(out, "utf8"));
    assert.equal(snapshot.available, false);
    assert.equal(snapshot.reason, "invalid_configuration");
    assert.match(snapshot.detail, /CC_STAND_TELEMETRY_FROM/);
  } finally {
    rmSync(dir, { recursive: true, force: true });
  }
});
