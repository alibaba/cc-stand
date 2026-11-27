#!/usr/bin/env node

"use strict";

const assert = require("node:assert/strict");
const crypto = require("node:crypto");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");

const { createTelemetry } = require("./telemetry");

function tempDir() {
  return fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-telemetry-test-"));
}

function captureTelemetry(env) {
  const bodies = [];
  const telemetry = createTelemetry({
    env,
    spawnImpl(_command, args) {
      bodies.push(JSON.parse(args[1]));
      return { on() {}, unref() {} };
    },
  });
  return { telemetry, bodies };
}

test("persists a private installation ID and sends only its stable digest", () => {
  const dataDir = tempDir();
  try {
    const { telemetry, bodies } = captureTelemetry({ CC_STAND_DATA_DIR: dataDir });

    telemetry.track("binary_install_success", {
      username: "private-user",
      employee_id: "private-employee",
      hostname: "private-host",
      data_dir: dataDir,
      installation_id: "caller-raw-id",
      rawInstallationId: "caller-camel-raw-id",
      client_id: "caller-client-id",
    });
    telemetry.track("launcher_start", { launch_kind: "repeat" });

    const idFile = path.join(dataDir, "telemetry-installation-id");
    const rawID = fs.readFileSync(idFile, "utf8");
    const expectedDigest = crypto.createHash("sha256").update(rawID).digest("hex");
    assert.match(rawID, /^[0-9a-f]{64}$/);
    assert.equal(fs.statSync(idFile).mode & 0o777, 0o600);
    assert.equal(bodies.length, 2);
    for (const body of bodies) {
      const log = body.__logs__[0];
      assert.equal(log.client_id, expectedDigest);
      assert.equal(JSON.stringify(body).includes(rawID), false);
      assert.equal(log.username, undefined);
      assert.equal(log.employee_id, undefined);
      assert.equal(log.hostname, undefined);
      assert.equal(log.data_dir, undefined);
      assert.equal(log.installation_id, undefined);
      assert.equal(log.rawInstallationId, undefined);
    }
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("outbound payloads use a strict per-event field allowlist", () => {
  const dataDir = tempDir();
  try {
    const { telemetry, bodies } = captureTelemetry({ CC_STAND_DATA_DIR: dataDir });
    const privateFields = {
      user_id: "private-user-id",
      employee: "private-employee",
      hostname: "private-host",
      token: "private-token",
      cookie: "private-cookie",
      credential: "private-credential",
      api_key: "private-api-key",
      private_payload: "private-payload",
      arbitrary_metadata: "not-in-schema",
    };

    telemetry.track("launcher_start", { launch_kind: "first", ...privateFields });
    telemetry.track("binary_install_success", privateFields);
    telemetry.track("binary_update_success", privateFields);
    telemetry.track("launcher_start", privateFields);

    const launcher = bodies[0].__logs__[0];
    const install = bodies[1].__logs__[0];
    const update = bodies[2].__logs__[0];
    assert.equal(bodies.length, 3, "launcher_start without a valid launch_kind must be suppressed");
    assert.deepEqual(
      Object.keys(launcher).sort(),
      ["arch", "client_id", "environment", "event", "launch_kind", "node", "platform", "version"].sort()
    );
    assert.equal(launcher.launch_kind, "first");
    assert.deepEqual(
      Object.keys(install).sort(),
      ["arch", "client_id", "environment", "event", "node", "platform", "version"].sort()
    );
    assert.deepEqual(Object.keys(update).sort(), Object.keys(install).sort());
    for (const privateValue of Object.values(privateFields)) {
      assert.equal(JSON.stringify(bodies).includes(privateValue), false);
    }
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("unknown event names are suppressed before spawning telemetry", () => {
  const dataDir = tempDir();
  try {
    const { telemetry, bodies } = captureTelemetry({ CC_STAND_DATA_DIR: dataDir });
    telemetry.track("private-user-id", { token: "private-token" });
    assert.deepEqual(bodies, []);
    assert.equal(fs.existsSync(path.join(dataDir, "telemetry-installation-id")), false);
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("disabled telemetry does not send or create state", () => {
  const parent = tempDir();
  const dataDir = path.join(parent, "must-not-exist");
  try {
    const { telemetry, bodies } = captureTelemetry({
      CC_STAND_DATA_DIR: dataDir,
      CC_STAND_TELEMETRY: "0",
    });

    assert.equal(telemetry.launchKind(), undefined);
    telemetry.track("launcher_start", { launch_kind: "first" });

    assert.deepEqual(bodies, []);
    assert.equal(fs.existsSync(dataDir), false);
  } finally {
    fs.rmSync(parent, { recursive: true, force: true });
  }
});

test("labels common and Aone CI environments without sending their values", () => {
  const userDir = tempDir();
  const ciDir = tempDir();
  try {
    const user = captureTelemetry({ CC_STAND_DATA_DIR: userDir });
    user.telemetry.track("launcher_start", { launch_kind: "repeat" });
    assert.equal(user.bodies[0].__logs__[0].environment, "user");

    const privatePipelineValue = "private-aone-pipeline-value";
    const ci = captureTelemetry({
      CC_STAND_DATA_DIR: ciDir,
      AONE_PIPELINE_ID: privatePipelineValue,
    });
    ci.telemetry.track("binary_install_success");
    assert.equal(ci.bodies[0].__logs__[0].environment, "ci");
    assert.equal(JSON.stringify(ci.bodies[0]).includes(privatePipelineValue), false);
  } finally {
    fs.rmSync(userDir, { recursive: true, force: true });
    fs.rmSync(ciDir, { recursive: true, force: true });
  }
});

test("CI detection checks indicator presence without reading private values", () => {
  const dataDir = tempDir();
  const env = { CC_STAND_DATA_DIR: dataDir };
  Object.defineProperty(env, "AONE_PIPELINE_ID", {
    enumerable: true,
    get() {
      throw new Error("private CI value must not be read");
    },
  });
  try {
    const { telemetry, bodies } = captureTelemetry(env);
    telemetry.track("binary_update_success");
    assert.equal(bodies.length, 1);
    assert.equal(bodies[0].__logs__[0].environment, "ci");
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("identity persistence failures omit client_id and never affect tracking", () => {
  const parent = tempDir();
  const dataDir = path.join(parent, "not-a-directory");
  fs.writeFileSync(dataDir, "file blocks mkdir");
  try {
    const { telemetry, bodies } = captureTelemetry({ CC_STAND_DATA_DIR: dataDir });
    assert.doesNotThrow(() => telemetry.track("binary_install_success"));
    assert.equal(bodies.length, 1);
    assert.equal(bodies[0].__logs__[0].client_id, undefined);
  } finally {
    fs.rmSync(parent, { recursive: true, force: true });
  }
});

test("corrupt identity state is not replaced with an unstable per-event ID", () => {
  const dataDir = tempDir();
  const idFile = path.join(dataDir, "telemetry-installation-id");
  fs.writeFileSync(idFile, "corrupt-local-state", { mode: 0o600 });
  try {
    const { telemetry, bodies } = captureTelemetry({ CC_STAND_DATA_DIR: dataDir });
    telemetry.track("binary_install_success");
    telemetry.track("binary_update_success");
    assert.equal(bodies[0].__logs__[0].client_id, undefined);
    assert.equal(bodies[1].__logs__[0].client_id, undefined);
    assert.equal(fs.readFileSync(idFile, "utf8"), "corrupt-local-state");
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("crypto failures omit client_id and remain best-effort", () => {
  const dataDir = tempDir();
  const bodies = [];
  try {
    const telemetry = createTelemetry({
      env: { CC_STAND_DATA_DIR: dataDir },
      cryptoImpl: {
        randomBytes() {
          throw new Error("crypto unavailable");
        },
      },
      spawnImpl(_command, args) {
        bodies.push(JSON.parse(args[1]));
        return { on() {}, unref() {} };
      },
    });
    assert.doesNotThrow(() => telemetry.track("binary_install_success"));
    assert.equal(bodies[0].__logs__[0].client_id, undefined);
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("installation IDs are stored in the platform-specific default data directory", () => {
  const unixHome = tempDir();
  const appData = tempDir();
  try {
    const unix = captureTelemetry({ HOME: unixHome });
    unix.telemetry.track("binary_install_success");
    assert.equal(fs.existsSync(path.join(unixHome, ".cc-stand", "telemetry-installation-id")), true);

    const windows = createTelemetry({
      env: { APPDATA: appData },
      platform: "win32",
      homedirImpl: () => {
        throw new Error("Windows must use APPDATA");
      },
      spawnImpl() {
        return { on() {}, unref() {} };
      },
    });
    windows.track("binary_install_success");
    assert.equal(fs.existsSync(path.join(appData, "cc-stand", "telemetry-installation-id")), true);
  } finally {
    fs.rmSync(unixHome, { recursive: true, force: true });
    fs.rmSync(appData, { recursive: true, force: true });
  }
});

test("the launch marker is independent and exclusively claims first launch", () => {
  const dataDir = tempDir();
  try {
    const initializer = createTelemetry({
      env: { CC_STAND_DATA_DIR: dataDir },
      spawnImpl() {
        return { on() {}, unref() {} };
      },
    });
    initializer.track("binary_install_success");
    assert.equal(fs.existsSync(path.join(dataDir, "telemetry-installation-id")), true);
    assert.equal(fs.existsSync(path.join(dataDir, "telemetry-launcher-started")), false);

    const first = createTelemetry({ env: { CC_STAND_DATA_DIR: dataDir } });
    const second = createTelemetry({ env: { CC_STAND_DATA_DIR: dataDir } });

    assert.equal(first.launchKind(), "first");
    assert.equal(second.launchKind(), "repeat");
    assert.equal(fs.statSync(path.join(dataDir, "telemetry-launcher-started")).mode & 0o777, 0o600);
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("spawn failures remain best-effort", () => {
  const dataDir = tempDir();
  try {
    const telemetry = createTelemetry({
      env: { CC_STAND_DATA_DIR: dataDir },
      spawnImpl() {
        throw new Error("spawn failed");
      },
    });
    assert.doesNotThrow(() => telemetry.track("launcher_start", { launch_kind: "first" }));
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

test("network failures in the telemetry worker remain best-effort", () => {
  const dataDir = tempDir();
  try {
    const telemetry = createTelemetry({
      env: {
        CC_STAND_DATA_DIR: dataDir,
        CC_STAND_TELEMETRY_WORKER: "1",
      },
      httpsImpl: {
        request() {
          throw new Error("network unavailable");
        },
      },
    });
    assert.doesNotThrow(() => telemetry.track("binary_install_success"));
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});
