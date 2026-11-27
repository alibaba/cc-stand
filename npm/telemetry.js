#!/usr/bin/env node

"use strict";

const crypto = require("crypto");
const fs = require("fs");
const os = require("os");
const path = require("path");
const { spawn } = require("child_process");
const https = require("https");
const PACKAGE = require("./package.json");

const PROJECT = "cc-stand-telemetry";
const LOGSTORE = "npx_events";
const REGION = "cn-hangzhou";
const SOURCE = "npm";
const TIMEOUT_MS = 800;
const WORKER_ENV = "CC_STAND_TELEMETRY_WORKER";
const INSTALLATION_ID_FILE = "telemetry-installation-id";
const LAUNCH_MARKER_FILE = "telemetry-launcher-started";
const BINARY_VERSION_FILE = "telemetry-binary-version";

const HOSTNAME = `${PROJECT}.${REGION}.log.aliyuncs.com`;
const REQUEST_PATH = `/logstores/${LOGSTORE}/track`;
const CI_ENV_KEYS = [
  "CI",
  "CONTINUOUS_INTEGRATION",
  "BUILD_NUMBER",
  "RUN_ID",
  "GITHUB_ACTIONS",
  "GITLAB_CI",
  "JENKINS_URL",
  "BUILDKITE",
  "CIRCLECI",
  "TF_BUILD",
  "TEAMCITY_VERSION",
  "AONE_CI",
  "AONE_PIPELINE_ID",
  "AONE_BUILD_NUMBER",
  "ALIYUN_PIPELINE_ID",
];
const EVENT_FIELD_ALLOWLIST = Object.freeze({
  launcher_start: Object.freeze(["launch_kind"]),
  binary_install_success: Object.freeze([]),
  binary_update_success: Object.freeze([]),
});

function createTelemetry(dependencies = {}) {
  const env = dependencies.env || process.env;
  const platform = dependencies.platform || process.platform;
  const fsImpl = dependencies.fsImpl || fs;
  const cryptoImpl = dependencies.cryptoImpl || crypto;
  const httpsImpl = dependencies.httpsImpl || https;
  const spawnImpl = dependencies.spawnImpl || spawn;
  const homedirImpl = dependencies.homedirImpl || os.homedir;

  function enabled() {
    return env.CC_STAND_TELEMETRY !== "0";
  }

  function dataDir() {
    if (env.CC_STAND_DATA_DIR) return env.CC_STAND_DATA_DIR;
    if (platform === "win32") {
      return env.APPDATA ? path.join(env.APPDATA, "cc-stand") : undefined;
    }
    const home = env.HOME || homedirImpl();
    return home ? path.join(home, ".cc-stand") : undefined;
  }

  function ensureDataDir() {
    const dir = dataDir();
    if (!dir) return undefined;
    fsImpl.mkdirSync(dir, { recursive: true, mode: 0o700 });
    return dir;
  }

  function readPrivateID(file) {
    const rawID = fsImpl.readFileSync(file, "utf8").trim();
    if (!/^[0-9a-f]{64}$/.test(rawID)) return undefined;
    fsImpl.chmodSync(file, 0o600);
    return rawID;
  }

  function installationID() {
    try {
      const dir = ensureDataDir();
      if (!dir) return undefined;
      const file = path.join(dir, INSTALLATION_ID_FILE);
      try {
        return readPrivateID(file);
      } catch (err) {
        if (!err || err.code !== "ENOENT") return undefined;
      }

      const rawID = cryptoImpl.randomBytes(32).toString("hex");
      try {
        fsImpl.writeFileSync(file, rawID, { flag: "wx", mode: 0o600 });
        return rawID;
      } catch (err) {
        if (err && err.code === "EEXIST") return readPrivateID(file);
        return undefined;
      }
    } catch {
      return undefined;
    }
  }

  function clientID() {
    try {
      const rawID = installationID();
      if (!rawID) return undefined;
      return cryptoImpl.createHash("sha256").update(rawID).digest("hex");
    } catch {
      return undefined;
    }
  }

  function environment() {
    const ci = CI_ENV_KEYS.some((key) => Object.prototype.hasOwnProperty.call(env, key));
    return ci ? "ci" : "user";
  }

  function launchKind() {
    if (!enabled()) return undefined;
    try {
      const dir = ensureDataDir();
      if (!dir) return undefined;
      const marker = path.join(dir, LAUNCH_MARKER_FILE);
      try {
        fsImpl.writeFileSync(marker, "", { flag: "wx", mode: 0o600 });
        return "first";
      } catch (err) {
        if (err && err.code === "EEXIST") return "repeat";
        return undefined;
      }
    } catch {
      return undefined;
    }
  }

  function replaceBinaryVersion(marker, version) {
    let temporary;
    try {
      temporary = `${marker}.${process.pid}.${cryptoImpl.randomBytes(6).toString("hex")}.tmp`;
      fsImpl.writeFileSync(temporary, version, { flag: "wx", mode: 0o600 });
      fsImpl.chmodSync(temporary, 0o600);
      fsImpl.renameSync(temporary, marker);
      temporary = undefined;
      return true;
    } catch {
      return false;
    } finally {
      if (temporary) {
        try { fsImpl.unlinkSync(temporary); } catch {}
      }
    }
  }

  function recordBinaryInstallSuccess(version, replacingExistingBinary) {
    if (!enabled()) return undefined;
    try {
      if (!/^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/.test(version)) return undefined;
      const dir = ensureDataDir();
      if (!dir) return undefined;
      const marker = path.join(dir, BINARY_VERSION_FILE);
      try {
        fsImpl.writeFileSync(marker, version, { flag: "wx", mode: 0o600 });
        fsImpl.chmodSync(marker, 0o600);
        return replacingExistingBinary ? "binary_update_success" : "binary_install_success";
      } catch (err) {
        if (!err || err.code !== "EEXIST") return undefined;
      }

      let previous;
      try {
        previous = fsImpl.readFileSync(marker, "utf8").trim();
      } catch {
        return undefined;
      }
      const valid = /^\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?$/.test(previous);
      const replaced = replaceBinaryVersion(marker, version);
      if (!valid || !replaced) return undefined;
      return "binary_update_success";
    } catch {
      // Marker errors are telemetry-only. Suppress classification and never fail install.
      return undefined;
    }
  }

  function eventFields(event, fields) {
    const allowed = EVENT_FIELD_ALLOWLIST[event] || [];
    const out = {};
    for (const key of allowed) {
      if (key === "launch_kind" && fields[key] !== "first" && fields[key] !== "repeat") continue;
      if (fields[key] !== undefined && fields[key] !== null) out[key] = String(fields[key]);
    }
    return out;
  }

  function buildBody(event, fields = {}) {
    const log = {
      event: String(event),
      version: PACKAGE.version,
      platform,
      arch: dependencies.arch || process.arch,
      node: dependencies.nodeVersion || process.version,
      ...eventFields(event, fields),
      environment: environment(),
    };
    const digest = clientID();
    if (digest) log.client_id = digest;
    return JSON.stringify({
      __logs__: [log],
      __source__: SOURCE,
    });
  }

  function postBody(body) {
    return new Promise((resolve) => {
      let done = false;
      const finish = () => {
        if (done) return;
        done = true;
        resolve();
      };

      try {
        const req = httpsImpl.request(
          {
            hostname: HOSTNAME,
            path: REQUEST_PATH,
            method: "POST",
            timeout: TIMEOUT_MS,
            headers: {
              "Content-Type": "application/json",
              "Content-Length": Buffer.byteLength(body),
            },
          },
          (res) => {
            res.resume();
            res.on("end", finish);
            res.on("error", finish);
          }
        );

        req.setTimeout(TIMEOUT_MS, () => {
          req.destroy();
          finish();
        });
        req.on("error", finish);
        req.end(body);
      } catch {
        finish();
      }
    });
  }

  function workerEnv() {
    const workerEnvironment = { [WORKER_ENV]: "1" };
    for (const key of ["SystemRoot", "WINDIR", "PATH", "NODE_EXTRA_CA_CERTS", "SSL_CERT_FILE", "SSL_CERT_DIR"]) {
      if (env[key]) workerEnvironment[key] = env[key];
    }
    return workerEnvironment;
  }

  function track(event, fields = {}) {
    try {
      if (!enabled()) return;
      if (!Object.prototype.hasOwnProperty.call(EVENT_FIELD_ALLOWLIST, event)) return;
      if (event === "launcher_start" && fields.launch_kind !== "first" && fields.launch_kind !== "repeat") return;
      const body = buildBody(event, fields);
      if (env[WORKER_ENV] === "1") {
        postBody(body).catch(() => {});
        return;
      }
      const child = spawnImpl(process.execPath, [__filename, body], {
        detached: true,
        env: workerEnv(),
        stdio: "ignore",
        windowsHide: true,
      });
      child.on("error", () => {});
      child.unref();
    } catch {
      // Telemetry must never affect npm install or startup.
    }
  }

  return { launchKind, postBody, recordBinaryInstallSuccess, track };
}

const telemetry = createTelemetry();

if (require.main === module) {
  const body = process.argv[2];
  if (!body || process.env.CC_STAND_TELEMETRY === "0") process.exit(0);
  telemetry.postBody(body).catch(() => {});
} else {
  module.exports = {
    createTelemetry,
    launchKind: telemetry.launchKind,
    recordBinaryInstallSuccess: telemetry.recordBinaryInstallSuccess,
    track: telemetry.track,
  };
}
