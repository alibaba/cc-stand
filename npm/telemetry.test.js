#!/usr/bin/env node

"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const telemetry = require("./telemetry");
const { installBinary } = require("./install");
const { main } = require("./run");

test("public telemetry hook is a local no-op", () => {
  assert.equal(telemetry.enabled, false);
  assert.equal(telemetry.launchKind(), undefined);
  assert.equal(telemetry.recordBinaryInstallSuccess("2.6.8", false), undefined);
  assert.doesNotThrow(() => telemetry.track("launcher_start", { launch_kind: "first" }));
  assert.doesNotThrow(() => telemetry.track("binary_install_success"));
  assert.doesNotThrow(() => telemetry.track("unknown-event"));
});

test("public telemetry hook never spawns a background worker", () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-noop-state-"));
  const script = `
    const fs = require("fs");
    const telemetry = require(${JSON.stringify(path.join(__dirname, "telemetry.js"))});
    telemetry.track("launcher_start", { launch_kind: "first" });
    setTimeout(() => process.stdout.write("exited"), 300);
  `;
  try {
    const { execFileSync } = require("node:child_process");
    const out = execFileSync(process.execPath, ["-e", script], {
      encoding: "utf8",
      env: { ...process.env, CC_STAND_DATA_DIR: dataDir, CC_STAND_TELEMETRY: "1" },
    });
    assert.equal(out, "exited");
    assert.deepEqual(fs.readdirSync(dataDir), []);
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("install succeeds and reports no events with the public hook", async () => {
  const rootDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-noop-"));
  try {
    await installBinary({
      platform: "linux",
      arch: "x64",
      rootDir,
      downloadImpl: async () => Buffer.from("archive"),
      extractTarGzImpl: (_data, binDir, name) => fs.writeFileSync(path.join(binDir, name), "bin"),
      execSyncImpl() {
        throw new Error("unexpected exec");
      },
    });
    assert.equal(fs.existsSync(path.join(rootDir, "bin", "cc-stand")), true);
  } finally {
    fs.rmSync(rootDir, { recursive: true, force: true });
  }
});

test("launcher runs the binary with the public hook", () => {
  const calls = [];
  main({
    args: ["doctor"],
    binaryPath: "/unused/cc-stand",
    ensureBinaryImpl() {},
    execFileSyncImpl(_binary, args) {
      calls.push(args);
    },
    env: { CC_STAND_SKIP_BOOTSTRAP: "1" },
  });
  assert.deepEqual(calls, [["doctor"]]);
});
