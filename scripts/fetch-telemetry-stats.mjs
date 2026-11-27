import crypto from "node:crypto";
import { execFileSync, execSync } from "node:child_process";
import fs from "node:fs";
import https from "node:https";

// Commit 7d301bf1 introduced the anonymous lifecycle schema at this instant.
// SLS min(__time__) supplies the observed start; this is only a not-before bound
// and a no-data snapshot fallback, so elapsed days never mature without events.
export const DEFAULT_COLLECTION_STARTED_AT = "2026-07-21T03:58:07.000Z";
const DAY_SECONDS = 24 * 60 * 60;
const DEVICE_EVENTS = ["launcher_start", "binary_install_success", "binary_update_success"];
const USAGE_EVENTS = ["npx_run", "binary_download_success", ...DEVICE_EVENTS];

function compactNum(value) {
  const number = Number(value);
  return Number.isFinite(number) ? number : 0;
}

function resultRows(raw) {
  if (Array.isArray(raw)) return raw;
  if (raw && Array.isArray(raw.logs)) return raw.logs;
  if (raw && Array.isArray(raw.__logs__)) return raw.__logs__;
  return [];
}

function dayKey(date) {
  return date.toISOString().slice(0, 10);
}

function utcDayStartSeconds(date) {
  return Date.UTC(date.getUTCFullYear(), date.getUTCMonth(), date.getUTCDate()) / 1000;
}

function lastDays(days, endSeconds) {
  const endDay = new Date(utcDayStartSeconds(new Date(endSeconds * 1000)) * 1000);
  const keys = [];
  for (let offset = days - 1; offset >= 0; offset -= 1) {
    const date = new Date(endDay);
    date.setUTCDate(endDay.getUTCDate() - offset);
    keys.push(dayKey(date));
  }
  return keys;
}

function firstCompleteUtcDaySeconds(collectionStartedAt) {
  const startSeconds = collectionStartedAt.getTime() / 1000;
  const dayStart = utcDayStartSeconds(collectionStartedAt);
  return startSeconds === dayStart ? dayStart : dayStart + DAY_SECONDS;
}

function dateFromSls(value) {
  if (value === undefined || value === null || value === "") return null;
  const numeric = Number(value);
  if (Number.isFinite(numeric) && numeric <= 0) return null;
  const date = Number.isFinite(numeric)
    ? new Date(numeric < 1e12 ? numeric * 1000 : numeric)
    : new Date(value);
  return Number.isFinite(date.getTime()) ? date : null;
}

function accumulation(collectionStartedAt, now, trendKeys) {
  const todayFrom = utcDayStartSeconds(now);
  const firstCompleteDay = firstCompleteUtcDaySeconds(collectionStartedAt);
  return {
    completeUtcDays: Math.max(0, Math.floor((todayFrom - firstCompleteDay) / DAY_SECONDS)),
    completeDauKeys: trendKeys.filter((key) => {
      const seconds = Date.parse(`${key}T00:00:00Z`) / 1000;
      return seconds >= firstCompleteDay && seconds < todayFrom;
    }),
  };
}

function eventCondition(events) {
  return events.map((event) => `event = '${event}'`).join(" or ");
}

function eligibleCondition() {
  return `(${eventCondition(DEVICE_EVENTS)}) and client_id is not null and trim(client_id) <> '' and environment <> 'ci'`;
}

export function buildQueryPlan({ now = new Date(), from, collectionStartedAt, trendDays = 30 } = {}) {
  const nowDate = new Date(now);
  const fromDate = new Date(from || "2026-01-01T00:00:00Z");
  const collectionDate = new Date(collectionStartedAt || DEFAULT_COLLECTION_STARTED_AT);
  if (!Number.isFinite(nowDate.getTime()) || !Number.isFinite(fromDate.getTime()) || !Number.isFinite(collectionDate.getTime())) {
    throw new Error("invalid telemetry date configuration");
  }
  const normalizedTrendDays = Math.max(1, Math.min(90, Number(trendDays) || 30));
  const to = Math.floor(nowDate.getTime() / 1000);
  const todayFrom = utcDayStartSeconds(nowDate);
  const collectionFrom = Math.floor(collectionDate.getTime() / 1000);
  const trendKeys = lastDays(normalizedTrendDays, to);
  const trendFrom = Date.parse(`${trendKeys[0]}T00:00:00Z`) / 1000;
  const { completeUtcDays, completeDauKeys } = accumulation(collectionDate, nowDate, trendKeys);
  const usage = eventCondition(USAGE_EVENTS);
  const eligible = eligibleCondition();
  const totals = `* | select sum(case when ${usage} then 1 else 0 end) as total_events, sum(case when event = 'npx_run' then 1 else 0 end) as npx_runs, sum(case when event = 'binary_download_success' then 1 else 0 end) as binary_downloads, sum(case when event = 'launcher_start' then 1 else 0 end) as launcher_starts, sum(case when event = 'binary_install_success' and ${eligible} then 1 else 0 end) as first_installs, sum(case when event = 'binary_update_success' and ${eligible} then 1 else 0 end) as updates, sum(case when event = 'launcher_start' and launch_kind = 'first' and ${eligible} then 1 else 0 end) as first_launches, sum(case when event = 'launcher_start' and launch_kind = 'repeat' and ${eligible} then 1 else 0 end) as repeat_launches`;
  const platforms = `* | select platform, sum(case when ${usage} then 1 else 0 end) as total_events, sum(case when event = 'npx_run' then 1 else 0 end) as npx_runs, sum(case when event = 'binary_download_success' then 1 else 0 end) as binary_downloads group by platform order by total_events desc limit 6`;
  const daily = `* | select date_format(from_unixtime(__time__, 'UTC'), '%Y-%m-%d') as day, sum(case when ${usage} then 1 else 0 end) as total_events, sum(case when event = 'npx_run' then 1 else 0 end) as npx_runs, sum(case when event = 'binary_download_success' then 1 else 0 end) as binary_downloads, approx_distinct(case when ${eligible} then client_id else null end) as dau group by day order by day`;
  const activeDevices = `* | select approx_distinct(client_id) as active_devices where ${eligible}`;
  const collectionStart = `* | select min(__time__) as collection_started_at where ${eligible}`;

  return {
    now: nowDate,
    from: fromDate,
    collectionStartedAt: collectionDate,
    trendDays: normalizedTrendDays,
    trendKeys,
    completeDauKeys,
    completeUtcDays,
    windows: {
      to,
      trendFrom,
      todayFrom: Math.min(to, Math.max(collectionFrom, todayFrom)),
      rolling7From: Math.min(to, Math.max(collectionFrom, todayFrom - 6 * DAY_SECONDS)),
      rolling30From: Math.min(to, Math.max(collectionFrom, todayFrom - 29 * DAY_SECONDS)),
    },
    queries: { totals, platforms, daily, activeDevices, collectionStart },
  };
}

export function shapeTelemetrySnapshot({ plan, project, logstore, raw, updatedAt = new Date() }) {
  const totals = resultRows(raw.totals)[0] || {};
  const platformRows = resultRows(raw.platforms);
  const dailyRows = resultRows(raw.daily);
  const active = resultRows(raw.activeDevices)[0] || {};
  const observedStart = dateFromSls((resultRows(raw.collectionStart)[0] || {}).collection_started_at);
  const hasObservedStart = Boolean(observedStart);
  const collectionStartedAt = observedStart && observedStart > plan.collectionStartedAt
    ? observedStart
    : plan.collectionStartedAt;
  const observedAccumulation = hasObservedStart
    ? accumulation(collectionStartedAt, plan.now, plan.trendKeys)
    : { completeUtcDays: 0, completeDauKeys: [] };
  const dailyByDay = new Map(dailyRows.map((row) => [row.day, row]));
  const platforms = platformRows.map((row) => ({
    platform: row.platform || "unknown",
    total_events: compactNum(row.total_events),
    npx_runs: compactNum(row.npx_runs),
    binary_downloads: compactNum(row.binary_downloads),
  }));
  const daily = plan.trendKeys.map((day) => {
    const row = dailyByDay.get(day) || {};
    return {
      day,
      total_events: compactNum(row.total_events),
      npx_runs: compactNum(row.npx_runs),
      binary_downloads: compactNum(row.binary_downloads),
    };
  });
  const dailyDau = observedAccumulation.completeDauKeys.map((day) => ({
    day,
    active_devices: compactNum((dailyByDay.get(day) || {}).dau),
  }));

  return {
    available: true,
    project,
    logstore,
    from: plan.from.toISOString(),
    to: plan.now.toISOString(),
    updated_at: new Date(updatedAt).toISOString(),
    trend_days: plan.trendDays,
    total_events: compactNum(totals.total_events),
    npx_runs: compactNum(totals.npx_runs),
    binary_downloads: compactNum(totals.binary_downloads),
    platforms,
    daily,
    collection_started_at: collectionStartedAt.toISOString(),
    lifecycle_collection_started: hasObservedStart,
    complete_utc_days: observedAccumulation.completeUtcDays,
    current_dau: compactNum(active.current_dau),
    active_devices_7d: compactNum(active.active_devices_7d),
    active_devices_30d: compactNum(active.active_devices_30d),
    launcher_starts: compactNum(totals.launcher_starts),
    first_installs: compactNum(totals.first_installs),
    updates: compactNum(totals.updates),
    first_launches: compactNum(totals.first_launches),
    repeat_launches: compactNum(totals.repeat_launches),
    daily_dau: dailyDau,
  };
}

export async function fetchTelemetryStats({ requestLogs, plan, project, logstore, updatedAt = new Date() }) {
  const requestWindow = (params) => params.from < params.to ? requestLogs(params) : Promise.resolve([]);
  const [totals, platforms, daily, current, rolling7, rolling30, collectionStart] = await Promise.all([
    requestWindow({ from: Math.floor(plan.from.getTime() / 1000), to: plan.windows.to, query: plan.queries.totals, line: 1 }),
    requestWindow({ from: Math.floor(plan.from.getTime() / 1000), to: plan.windows.to, query: plan.queries.platforms, line: 10 }),
    requestWindow({ from: plan.windows.trendFrom, to: plan.windows.to, query: plan.queries.daily, line: plan.trendDays + 5 }),
    requestWindow({ from: plan.windows.todayFrom, to: plan.windows.to, query: plan.queries.activeDevices, line: 1 }),
    requestWindow({ from: plan.windows.rolling7From, to: plan.windows.to, query: plan.queries.activeDevices, line: 1 }),
    requestWindow({ from: plan.windows.rolling30From, to: plan.windows.to, query: plan.queries.activeDevices, line: 1 }),
    requestWindow({ from: Math.min(plan.windows.to, Math.floor(plan.collectionStartedAt.getTime() / 1000)), to: plan.windows.to, query: plan.queries.collectionStart, line: 1 }),
  ]);
  const activeDevices = [{
    current_dau: compactNum((resultRows(current)[0] || {}).active_devices),
    active_devices_7d: compactNum((resultRows(rolling7)[0] || {}).active_devices),
    active_devices_30d: compactNum((resultRows(rolling30)[0] || {}).active_devices),
  }];
  return shapeTelemetrySnapshot({
    plan,
    project,
    logstore,
    updatedAt,
    raw: { totals, platforms, daily, activeDevices, collectionStart },
  });
}

function normalizeCredential(raw) {
  if (!raw || typeof raw !== "object") return {};
  return {
    accessKeyId: raw.AccessKeyId || raw.access_key_id || raw.accessKeyId,
    accessKeySecret: raw.AccessKeySecret || raw.access_key_secret || raw.accessKeySecret,
    securityToken: raw.SecurityToken || raw.sts_token || raw.securityToken,
  };
}

function loadAliyunProfile(name, env) {
  const config = JSON.parse(execFileSync("aliyun", ["configure", "get", "--profile", name], {
    encoding: "utf8",
    timeout: 30000,
    stdio: ["ignore", "pipe", "pipe"],
  }));
  const credential = config.mode === "External" && config.process_command
    ? normalizeCredential(JSON.parse(execSync(config.process_command, {
      encoding: "utf8",
      timeout: 30000,
      stdio: ["ignore", "pipe", "pipe"],
    })))
    : normalizeCredential(config);
  return { credential, region: env.CC_STAND_TELEMETRY_REGION || config.region_id };
}

function canonicalQuery(params, encode) {
  return Object.keys(params).sort().map((key) => {
    const value = encode ? encodeURIComponent(params[key]) : params[key];
    return `${encode ? encodeURIComponent(key) : key}=${value}`;
  }).join("&");
}

function responseHeader(response, name) {
  const entry = Object.entries(response.headers || {})
    .find(([key]) => key.toLowerCase() === name.toLowerCase());
  const value = entry?.[1];
  return Array.isArray(value) ? value[0] : value;
}

export function createRequestLogs({
  endpoint,
  logstore,
  accessKeyId,
  accessKeySecret,
  securityToken,
  requestImpl = https.request,
  maxAttempts = 3,
}) {
  const attempts = Number.isInteger(maxAttempts) && maxAttempts > 0 ? maxAttempts : 3;
  const requestOnce = ({ from, to, query, line = 100 }) => new Promise((resolve, reject) => {
    const params = { from: String(from), line: String(line), query, to: String(to), type: "log" };
    const path = `/logstores/${logstore}`;
    const resource = `${path}?${canonicalQuery(params, false)}`;
    const date = new Date().toUTCString();
    const headers = {
      Date: date,
      "x-log-apiversion": "0.6.0",
      "x-log-bodyrawsize": "0",
      "x-log-signaturemethod": "hmac-sha1",
      "User-Agent": "cc-stand-release-pages",
    };
    if (securityToken) headers["x-acs-security-token"] = securityToken;
    const canonicalHeaders = Object.keys(headers)
      .filter((key) => key.toLowerCase().startsWith("x-log-"))
      .sort((a, b) => a.toLowerCase().localeCompare(b.toLowerCase()))
      .map((key) => `${key.toLowerCase()}:${headers[key]}`)
      .join("\n");
    const stringToSign = ["GET", "", "", date, `${canonicalHeaders}\n${resource}`].join("\n");
    const signature = crypto.createHmac("sha1", accessKeySecret).update(stringToSign).digest("base64");
    headers.Authorization = `LOG ${accessKeyId}:${signature}`;
    const request = requestImpl({
      hostname: endpoint,
      path: `${path}?${canonicalQuery(params, true)}`,
      method: "GET",
      headers,
      timeout: 10000,
    }, (response) => {
      const chunks = [];
      response.on("data", (chunk) => chunks.push(chunk));
      response.on("end", () => {
        const body = Buffer.concat(chunks).toString("utf8");
        if (response.statusCode < 200 || response.statusCode >= 300) {
          reject(new Error(`SLS HTTP ${response.statusCode}: ${body.slice(0, 240)}`));
          return;
        }
        try {
          resolve({ rows: JSON.parse(body), progress: responseHeader(response, "x-log-progress") });
        } catch (error) {
          reject(new Error(`parse SLS response: ${error.message}`));
        }
      });
    });
    request.on("timeout", () => request.destroy(new Error("SLS request timeout")));
    request.on("error", reject);
    request.end();
  });

  return async (params) => {
    for (let attempt = 1; attempt <= attempts; attempt += 1) {
      const response = await requestOnce(params);
      if (String(response.progress).toLowerCase() === "complete") return response.rows;
    }
    throw new Error(`SLS query remained incomplete after ${attempts} attempts; retry the telemetry refresh`);
  };
}

function unavailable({ reason, detail, project, logstore, collectionStartedAt }) {
  return {
    available: false,
    reason,
    detail: detail ? String(detail).slice(0, 240) : undefined,
    project,
    logstore,
    daily: [],
    daily_dau: [],
    collection_started_at: collectionStartedAt.toISOString(),
    updated_at: new Date().toISOString(),
  };
}

export async function runCli({
  argv = process.argv.slice(2),
  env = process.env,
  requestImpl = https.request,
  maxAttempts = 3,
} = {}) {
  const [outFile] = argv;
  if (!outFile) {
    console.error("usage: scripts/query-telemetry-stats.js <out-file>");
    return 2;
  }
  const project = env.CC_STAND_TELEMETRY_PROJECT || "cc-stand-telemetry";
  const logstore = env.CC_STAND_TELEMETRY_LOGSTORE || "npx_events";
  let region = env.CC_STAND_TELEMETRY_REGION || "cn-hangzhou";
  let accessKeyId = env.ALIBABA_CLOUD_ACCESS_KEY_ID || env.ALICLOUD_ACCESS_KEY_ID || env.ALIYUN_ACCESS_KEY_ID;
  let accessKeySecret = env.ALIBABA_CLOUD_ACCESS_KEY_SECRET || env.ALICLOUD_ACCESS_KEY_SECRET || env.ALIYUN_ACCESS_KEY_SECRET;
  let securityToken = env.ALIBABA_CLOUD_SECURITY_TOKEN || env.ALICLOUD_SECURITY_TOKEN || env.ALIYUN_SECURITY_TOKEN;
  const write = (snapshot) => fs.writeFileSync(outFile, `${JSON.stringify(snapshot, null, 2)}\n`);
  const collectionStartedAt = new Date(env.CC_STAND_TELEMETRY_COLLECTION_STARTED_AT || DEFAULT_COLLECTION_STARTED_AT);
  if (!Number.isFinite(collectionStartedAt.getTime())) {
    write(unavailable({
      reason: "invalid_configuration",
      detail: "CC_STAND_TELEMETRY_COLLECTION_STARTED_AT must be an ISO-8601 timestamp",
      project,
      logstore,
      collectionStartedAt: new Date(DEFAULT_COLLECTION_STARTED_AT),
    }));
    return 0;
  }
  let plan;
  try {
    plan = buildQueryPlan({
      now: new Date(),
      from: new Date(env.CC_STAND_TELEMETRY_FROM || "2026-01-01T00:00:00Z"),
      collectionStartedAt,
      trendDays: env.CC_STAND_TELEMETRY_DAYS || 30,
    });
  } catch (error) {
    write(unavailable({
      reason: "invalid_configuration",
      detail: `CC_STAND_TELEMETRY_FROM: ${error.message}`,
      project,
      logstore,
      collectionStartedAt,
    }));
    return 0;
  }
  if ((!accessKeyId || !accessKeySecret) && env.CC_STAND_TELEMETRY_ALIYUN_PROFILE) {
    try {
      const profile = loadAliyunProfile(env.CC_STAND_TELEMETRY_ALIYUN_PROFILE, env);
      region = profile.region || region;
      accessKeyId = profile.credential.accessKeyId;
      accessKeySecret = profile.credential.accessKeySecret;
      securityToken = profile.credential.securityToken;
    } catch (error) {
      write(unavailable({ reason: "profile_credentials_failed", detail: error.message, project, logstore, collectionStartedAt }));
      return 0;
    }
  }
  if (!accessKeyId || !accessKeySecret) {
    write(unavailable({ reason: "missing_credentials", project, logstore, collectionStartedAt }));
    return 0;
  }
  const endpoint = env.CC_STAND_TELEMETRY_ENDPOINT || `${project}.${region}.log.aliyuncs.com`;
  try {
    const snapshot = await fetchTelemetryStats({
      plan,
      project,
      logstore,
      requestLogs: createRequestLogs({
        endpoint,
        logstore,
        accessKeyId,
        accessKeySecret,
        securityToken,
        requestImpl,
        maxAttempts,
      }),
    });
    write(snapshot);
  } catch (error) {
    write(unavailable({ reason: "query_failed", detail: error.message, project, logstore, collectionStartedAt }));
  }
  return 0;
}
