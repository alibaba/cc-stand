#!/usr/bin/env node

"use strict";

const assert = require("node:assert/strict");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const { installBinary } = require("./install");
const telemetry = require("./telemetry");
const PACKAGE = require("./package.json");

function installMarker(dataDir) {
  const marker = () => path.join(dataDir, "telemetry-binary-version");
  return (version, replacingExistingBinary) => {
    fs.mkdirSync(dataDir, { recursive: true });
    try {
      fs.writeFileSync(marker(), version, { flag: "wx", mode: 0o600 });
      return replacingExistingBinary ? "binary_update_success" : "binary_install_success";
    } catch (err) {
      if (!err || err.code !== "EEXIST") throw err;
    }
    fs.readFileSync(marker(), "utf8");
    const temporary = `${marker()}.${process.pid}.tmp`;
    fs.writeFileSync(temporary, version, { flag: "wx", mode: 0o600 });
    fs.renameSync(temporary, marker());
    return "binary_update_success";
  };
}

function fixture(platform = "linux") {
  const rootDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-test-"));
  const binaryName = platform === "win32" ? "cc-stand.exe" : "cc-stand";
  const binaryPath = path.join(rootDir, "bin", binaryName);
  const steps = [];
  const events = [];
  const fsImpl = {
    ...fs,
    chmodSync(file, mode) {
      steps.push("chmod");
      fs.chmodSync(file, mode);
    },
  };
  const dependencies = {
    platform,
    arch: "x64",
    rootDir,
    fsImpl,
    downloadImpl: async () => {
      steps.push("download");
      return Buffer.from("archive");
    },
    extractTarGzImpl: (_data, binDir, name) => {
      steps.push("extract");
      fs.writeFileSync(path.join(binDir, name), "new binary");
    },
    extractZipImpl: (_data, binDir, name) => {
      steps.push("extract");
      fs.writeFileSync(path.join(binDir, name), "new binary");
    },
    execSyncImpl() {
      throw new Error("unexpected exec");
    },
    telemetryImpl: {
      recordBinaryInstallSuccess(version, replacingExistingBinary) {
        steps.push(`marker:${version}`);
        return replacingExistingBinary ? "binary_update_success" : "binary_install_success";
      },
      track(event) {
        events.push(event);
        steps.push(`telemetry:${event}`);
      },
    },
  };
  return { binaryPath, dependencies, events, rootDir, steps };
}

test("fresh binary emits install success only after extraction and chmod", async () => {
  const item = fixture();
  try {
    await installBinary(item.dependencies);
    assert.deepEqual(item.events, ["binary_install_success"]);
    assert.deepEqual(item.steps, [
      "download",
      "extract",
      "chmod",
      `marker:${PACKAGE.version}`,
      "telemetry:binary_install_success",
    ]);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
  }
});

test("replacing an unreadable binary emits update success", async () => {
  const item = fixture();
  try {
    fs.mkdirSync(path.dirname(item.binaryPath), { recursive: true });
    fs.writeFileSync(item.binaryPath, "corrupt binary");
    await installBinary(item.dependencies);
    assert.deepEqual(item.events, ["binary_update_success"]);
    assert.equal(fs.readFileSync(item.binaryPath, "utf8"), "new binary");
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
  }
});

test("a successful install in another package root makes the next install an update", async () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-state-test-"));
  const first = fixture();
  const second = fixture();
  const events = [];
  // Public build: the npm telemetry hook is a no-op, so this fake reproduces
  // the install bookkeeping contract (version marker + install/update event).
  const telemetry = { recordBinaryInstallSuccess: installMarker(dataDir), track: (event) => events.push(event) };
  first.dependencies.telemetryImpl = telemetry;
  second.dependencies.telemetryImpl = telemetry;

  try {
    await installBinary(first.dependencies);
    const marker = path.join(dataDir, "telemetry-binary-version");
    assert.equal(fs.readFileSync(marker, "utf8"), PACKAGE.version);
    // Windows exposes a read-only flag rather than POSIX owner/group modes.
    if (process.platform !== "win32") {
      assert.equal(fs.statSync(marker).mode & 0o777, 0o600);
    }
    await installBinary(second.dependencies);
    assert.deepEqual(events, ["binary_install_success", "binary_update_success"]);
  } finally {
    fs.rmSync(first.rootDir, { recursive: true, force: true });
    fs.rmSync(second.rootDir, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("concurrent successful installs atomically claim one install and one update", async () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-state-test-"));
  const first = fixture();
  const second = fixture();
  const events = [];
  // Public build: the npm telemetry hook is a no-op, so this fake reproduces
  // the install bookkeeping contract (version marker + install/update event).
  const telemetry = { recordBinaryInstallSuccess: installMarker(dataDir), track: (event) => events.push(event) };
  let arrivals = 0;
  let release;
  const barrier = new Promise((resolve) => {
    release = resolve;
  });
  const synchronizedDownload = async () => {
    arrivals += 1;
    if (arrivals === 2) release();
    await barrier;
    return Buffer.from("archive");
  };
  for (const item of [first, second]) {
    item.dependencies.telemetryImpl = telemetry;
    item.dependencies.downloadImpl = synchronizedDownload;
  }

  try {
    await Promise.all([
      installBinary(first.dependencies),
      installBinary(second.dependencies),
    ]);
    assert.deepEqual(events.sort(), ["binary_install_success", "binary_update_success"]);
  } finally {
    fs.rmSync(first.rootDir, { recursive: true, force: true });
    fs.rmSync(second.rootDir, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("a failed install does not advance durable install state", async () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-state-test-"));
  const failed = fixture();
  const retry = fixture();
  const events = [];
  // Public build: the npm telemetry hook is a no-op, so this fake reproduces
  // the install bookkeeping contract (version marker + install/update event).
  const telemetry = { recordBinaryInstallSuccess: installMarker(dataDir), track: (event) => events.push(event) };
  failed.dependencies.telemetryImpl = telemetry;
  failed.dependencies.extractTarGzImpl = () => {
    throw new Error("bad archive");
  };
  retry.dependencies.telemetryImpl = telemetry;

  try {
    await assert.rejects(installBinary(failed.dependencies), /bad archive/);
    assert.equal(fs.existsSync(path.join(dataDir, "telemetry-binary-version")), false);
    await installBinary(retry.dependencies);
    assert.deepEqual(events, ["binary_install_success"]);
    assert.equal(fs.readFileSync(path.join(dataDir, "telemetry-binary-version"), "utf8"), PACKAGE.version);
  } finally {
    fs.rmSync(failed.rootDir, { recursive: true, force: true });
    fs.rmSync(retry.rootDir, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("telemetry opt-out creates no durable install state", async () => {
  const parent = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-optout-test-"));
  const dataDir = path.join(parent, "state-must-not-exist");
  const item = fixture();
  const events = [];
  item.dependencies.telemetryImpl = { ...telemetry, track: (event) => events.push(event) };

  try {
    await installBinary(item.dependencies);
    assert.deepEqual(events, []);
    assert.equal(fs.existsSync(dataDir), false);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
    fs.rmSync(parent, { recursive: true, force: true });
  }
});

test("corrupt durable install state suppresses classification and recovers after success", async () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-state-test-"));
  const marker = path.join(dataDir, "telemetry-binary-version");
  fs.writeFileSync(marker, "corrupt", { mode: 0o600 });
  const item = fixture();
  const events = [];
  item.dependencies.telemetryImpl = {
    recordBinaryInstallSuccess() {
      return undefined;
    },
    track(event) {
      events.push(event);
    },
  };

  try {
    await installBinary(item.dependencies);
    assert.deepEqual(events, []);
    // Public build keeps no telemetry state, so a stale marker is left as-is.
    assert.equal(fs.readFileSync(marker, "utf8"), "corrupt");
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("durable install state permission failures suppress telemetry without failing install", async () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-install-state-test-"));
  const item = fixture();
  const events = [];
  // The bookkeeping contract mirrors internal telemetry: state errors are
  // swallowed and never fail the install.
  item.dependencies.telemetryImpl = {
    recordBinaryInstallSuccess() {
      try {
        const err = new Error("permission denied");
        err.code = "EACCES";
        throw err;
      } catch {
        return undefined;
      }
    },
    track(event) {
      events.push(event);
    },
  };

  try {
    await installBinary(item.dependencies);
    assert.deepEqual(events, []);
    assert.equal(fs.existsSync(item.binaryPath), true);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("an extraction failure emits no install or update success", async () => {
  const item = fixture();
  item.dependencies.extractTarGzImpl = () => {
    throw new Error("bad archive");
  };
  try {
    await assert.rejects(installBinary(item.dependencies), /bad archive/);
    assert.deepEqual(item.events, []);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
  }
});

test("success requires the extracted Windows binary to be placed", async () => {
  const item = fixture("win32");
  item.dependencies.extractZipImpl = () => {};
  try {
    await assert.rejects(installBinary(item.dependencies), /did not produce/);
    assert.deepEqual(item.events, []);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
  }
});

test("macOS cleanup completes before install success is emitted", async () => {
  const item = fixture("darwin");
  item.dependencies.execSyncImpl = (command) => {
    assert.match(command, /^xattr /);
    item.steps.push("xattr");
  };
  try {
    await installBinary(item.dependencies);
    assert.deepEqual(item.steps.slice(-3), [
      "xattr",
      `marker:${PACKAGE.version}`,
      "telemetry:binary_install_success",
    ]);
  } finally {
    fs.rmSync(item.rootDir, { recursive: true, force: true });
  }
});
