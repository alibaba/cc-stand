#!/usr/bin/env node

"use strict";

const assert = require("node:assert/strict");
const { execFileSync, spawnSync } = require("node:child_process");
const fs = require("node:fs");
const os = require("node:os");
const path = require("node:path");
const test = require("node:test");
const unixTest = process.platform === "win32" ? test.skip : test;
const { createTelemetry } = require("./telemetry");

const {
  bootstrapDependencies,
  dwsMeetsMinimum,
  extractVersion,
  isNewerOrEqual,
  main,
} = require("./run");

function writeExecutable(file, body) {
  fs.mkdirSync(path.dirname(file), { recursive: true });
  fs.writeFileSync(file, body, { mode: 0o755 });
}

test("bootstrapDependencies does not install Claude Code when claude is missing", () => {
  const markerDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-claude-install-test-"));
  const marker = path.join(markerDir, "called");
  const previous = {
    PATH: process.env.PATH,
    CC_STAND_SKIP_DWS_INSTALL: process.env.CC_STAND_SKIP_DWS_INSTALL,
    CC_STAND_CLAUDE_INSTALL_COMMAND: process.env.CC_STAND_CLAUDE_INSTALL_COMMAND,
  };

  try {
    process.env.PATH = markerDir;
    process.env.CC_STAND_SKIP_DWS_INSTALL = "1";
    process.env.CC_STAND_CLAUDE_INSTALL_COMMAND = `node -e "require('fs').writeFileSync(${JSON.stringify(marker)}, 'called')"`;

    bootstrapDependencies();

    assert.equal(fs.existsSync(marker), false);
  } finally {
    restoreEnv(previous);
    fs.rmSync(markerDir, { recursive: true, force: true });
  }
});

test("ensureDwsForPlatform skips POSIX bootstrap on Windows", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-windows-home-"));
  const marker = path.join(home, "installer-called");
  const installer = `node -e "require('fs').writeFileSync(${JSON.stringify(marker)}, 'called')"`;
  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("win32");`;
  const env = {
    ...process.env,
    HOME: home,
    CC_STAND_DWS_INSTALL_COMMAND: installer,
  };
  delete env.CC_STAND_SKIP_DWS_INSTALL;

  try {
    const result = spawnSync(process.execPath, ["-e", script], {
      cwd: __dirname,
      env,
      encoding: "utf8",
    });

    assert.equal(result.status, 0, result.stderr);
    assert.equal(fs.existsSync(marker), false);
    assert.match(result.stderr, /DWS auto-install is not available on Windows yet/);
  } finally {
    fs.rmSync(home, { recursive: true, force: true });
  }
});

test("extractVersion handles DWS version output", () => {
  assert.equal(extractVersion("dws version v1.0.48\n"), "1.0.48");
  assert.equal(extractVersion("1.2.3-beta.1\n"), "1.2.3-beta.1");
  assert.equal(extractVersion("no version here"), "");
});

test("DWS minimum version rejects v1.0.47", () => {
  assert.equal(isNewerOrEqual("1.0.47", "1.0.48"), false);
  assert.equal(isNewerOrEqual("1.0.48", "1.0.48"), true);
  assert.equal(isNewerOrEqual("1.0.49", "1.0.48"), true);
});

test("DWS version comparison ignores semver build metadata", () => {
  assert.equal(isNewerOrEqual("1.0.48+build.1", "1.0.48"), true);
  assert.equal(isNewerOrEqual("1.0.49+build.1", "1.0.48"), true);
  assert.equal(isNewerOrEqual("1.0.47+build.1", "1.0.48"), false);
  assert.equal(isNewerOrEqual("1.0.48-beta.1+build.1", "1.0.48"), false);
  assert.equal(isNewerOrEqual("1.0.48+build.1", "1.0.48-beta.1"), true);
});

test("launcher emits precise first/repeat startup telemetry", () => {
  const calls = [];
  main({
    args: ["doctor"],
    binaryPath: "/unused/cc-stand",
    ensureBinaryImpl() {},
    execFileSyncImpl(_binary, args) {
      calls.push(["exec", args]);
    },
    telemetryImpl: {
      launchKind() {
        calls.push(["launchKind"]);
        return "first";
      },
      track(event, fields) {
        calls.push(["track", event, fields]);
      },
    },
    env: { CC_STAND_SKIP_BOOTSTRAP: "1" },
    exitImpl(code) {
      throw new Error(`unexpected exit ${code}`);
    },
  });

  assert.deepEqual(calls, [
    ["launchKind"],
    ["track", "launcher_start", { launch_kind: "first" }],
    ["exec", ["doctor"]],
  ]);
});

test("launcher suppresses telemetry when launch classification state fails", () => {
  const dataDir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-launch-marker-failure-"));
  const fsImpl = {
    ...fs,
    writeFileSync(file, data, options) {
      if (path.basename(file) === "telemetry-launcher-started") {
        const err = new Error("permission denied");
        err.code = "EACCES";
        throw err;
      }
      return fs.writeFileSync(file, data, options);
    },
  };
  const bodies = [];
  const telemetry = createTelemetry({
    env: { CC_STAND_DATA_DIR: dataDir },
    fsImpl,
    spawnImpl(_command, args) {
      bodies.push(JSON.parse(args[1]));
      return { on() {}, unref() {} };
    },
  });

  try {
    main({
      args: ["doctor"],
      binaryPath: "/unused/cc-stand",
      ensureBinaryImpl() {},
      execFileSyncImpl() {},
      telemetryImpl: telemetry,
      env: { CC_STAND_SKIP_BOOTSTRAP: "1" },
    });
    assert.deepEqual(bodies, []);
  } finally {
    fs.rmSync(dataDir, { recursive: true, force: true });
  }
});

unixTest("dwsMeetsMinimum checks the real DWS binary version command", () => {
  const dir = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-version-"));
  const dws = path.join(dir, "dws");
  writeExecutable(dws, `#!/usr/bin/env bash
if [[ "$1" == "version" ]]; then
  echo "dws version v1.0.47"
  exit 0
fi
exit 2
`);

  assert.deepEqual(dwsMeetsMinimum(dws, "1.0.48"), { version: "1.0.47", ok: false });

  writeExecutable(dws, `#!/usr/bin/env bash
if [[ "$1" == "version" ]]; then
  echo "dws version v1.0.55-local"
  exit 0
fi
exit 2
`);
  assert.deepEqual(dwsMeetsMinimum(dws, "1.0.55"), { version: "1.0.55-local", ok: true });
});

unixTest("ensureDws upgrades v1.0.50 to the authorization minimum and installs the wrapper", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-home-"));
  const localBin = path.join(home, ".local", "bin");
  const oldDws = path.join(localBin, "dws");
  const installer = path.join(home, "install-new-dws.sh");

  writeExecutable(oldDws, `#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.50"
  exit 0
fi
echo "old dws should not handle runtime calls" >&2
exit 3
`);
  writeExecutable(installer, `#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$DWS_INSTALL_DIR"
cat > "$DWS_INSTALL_DIR/$DWS_INSTALL_NAME" <<'DWS'
#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.55"
  exit 0
fi
echo "new dws $*"
DWS
chmod +x "$DWS_INSTALL_DIR/$DWS_INSTALL_NAME"
`);

  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("linux");`;
  const result = spawnSync(process.execPath, ["-e", script], {
    cwd: __dirname,
    env: {
      ...process.env,
      HOME: home,
      CC_STAND_DWS_INSTALL_COMMAND: installer,
      CC_STAND_MIN_DWS_VERSION: "",
    },
    encoding: "utf8",
  });

  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /below required 1\.0\.55/);
  assert.equal(fs.existsSync(path.join(localBin, "dws.before-cc-stand-wrapper")), true);
  assert.equal(fs.existsSync(path.join(localBin, "dws-official")), true);
  const wrapper = fs.readFileSync(oldDws, "utf8");
  assert.ok(wrapper.includes('DWS_CHANNEL="${DWS_CHANNEL:-7fc02261ecddc57e5e7d9a0616353407aea0b891}"'));
  assert.ok(wrapper.includes('DINGTALK_DWS_AGENTCODE="${DINGTALK_DWS_AGENTCODE:-qwenwork}"'));
  assert.match(execFileSync(oldDws, ["version"], { encoding: "utf8" }), /v1\.0\.55/);
});

// 回归：installer exit 0 但没生成 dws 二进制时，ensureDws 应抛 "DWS download failed"，
// 且不提示 "wrapper from a previous install"（全新机器下该提示误导）。
unixTest("ensureDws fails with download-failed when installer exits 0 without binary", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-home-"));
  const localBin = path.join(home, ".local", "bin");
  const installer = path.join(home, "install-noop.sh");

  // installer 什么都不做就 exit 0（模拟 install.sh 内部 curl 失败被吞、但脚本退出 0）
  writeExecutable(installer, `#!/usr/bin/env bash
exit 0
`);

  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("linux");`;
  const result = spawnSync(process.execPath, ["-e", script], {
    cwd: __dirname,
    env: {
      ...process.env,
      HOME: home,
      CC_STAND_DWS_INSTALL_COMMAND: installer,
      CC_STAND_MIN_DWS_VERSION: "1.0.48",
    },
    encoding: "utf8",
  });

  // ensureDws 抛错 → 子进程非 0 退出
  assert.notEqual(result.status, 0, "ensureDws should have thrown");
  const combined = result.stdout + result.stderr;
  assert.match(combined, /DWS download failed/, `应报 download failed，实际: ${combined}`);
  assert.doesNotMatch(combined, /wrapper from a previous install/, `不应误导 stale-wrapper 提示，实际: ${combined}`);
  // 确认没误装 wrapper
  assert.equal(fs.existsSync(path.join(localBin, "dws")), false);
});

unixTest("ensureDws promotes installer default dws when DWS_INSTALL_NAME is ignored", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-home-"));
  const localBin = path.join(home, ".local", "bin");
  const dws = path.join(localBin, "dws");
  const official = path.join(localBin, "dws-official");
  const installer = path.join(home, "install-default-dws.sh");

  writeExecutable(official, `#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.47"
  exit 0
fi
echo "old official should be replaced" >&2
exit 3
`);
  writeExecutable(dws, `#!/usr/bin/env bash
set -euo pipefail
export DWS_CHANNEL="\${DWS_CHANNEL:-old}"
export DINGTALK_DWS_AGENTCODE="\${DINGTALK_DWS_AGENTCODE:-old}"
REAL_DWS="${official}"
exec "$REAL_DWS" "$@"
`);
  writeExecutable(installer, `#!/usr/bin/env bash
set -euo pipefail
mkdir -p "$DWS_INSTALL_DIR"
# Simulate an installer that ignores DWS_INSTALL_NAME and writes the default dws path.
cat > "$DWS_INSTALL_DIR/dws" <<'DWS'
#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.48"
  exit 0
fi
echo "new default dws $*"
DWS
chmod +x "$DWS_INSTALL_DIR/dws"
`);

  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("linux");`;
  const result = spawnSync(process.execPath, ["-e", script], {
    cwd: __dirname,
    env: {
      ...process.env,
      HOME: home,
      CC_STAND_DWS_INSTALL_COMMAND: installer,
      CC_STAND_MIN_DWS_VERSION: "1.0.48",
    },
    encoding: "utf8",
  });

  assert.equal(result.status, 0, result.stderr);
  assert.match(result.stdout, /below required 1\.0\.48/);
  assert.match(fs.readFileSync(dws, "utf8"), /DWS_CHANNEL/);
  assert.match(execFileSync(official, ["version"], { encoding: "utf8" }), /v1\.0\.48/);
  assert.match(execFileSync(dws, ["version"], { encoding: "utf8" }), /v1\.0\.48/);
});

// bundled 优先：CC_STAND_BIN 指向的 cc-stand 能落盘 dws-official 时，
// 不得再调用在线 installer（沙箱无外网场景的关键路径）。
unixTest("ensureDws prefers bundled DWS and skips the online installer", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-bundled-home-"));
  const localBin = path.join(home, ".local", "bin");
  const official = path.join(localBin, "dws-official");
  const onlineMarker = path.join(home, "online-installer-called");
  const fakeCcStand = path.join(home, "cc-stand-fake");

  writeExecutable(fakeCcStand, `#!/usr/bin/env bash
set -euo pipefail
if [[ "$1" == "dws" && "$2" == "install-bundled" ]]; then
  mkdir -p "$HOME/.local/bin"
  cat > "$HOME/.local/bin/dws-official" <<'DWS'
#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.55"
  exit 0
fi
exit 0
DWS
  chmod +x "$HOME/.local/bin/dws-official"
  cat > "$HOME/.local/bin/dws" <<'WRAPPER'
#!/usr/bin/env bash
export DWS_CHANNEL="\${DWS_CHANNEL:-x}"
export DINGTALK_DWS_AGENTCODE="\${DINGTALK_DWS_AGENTCODE:-x}"
REAL_DWS="\${DWS_REAL_BIN:-\$HOME/.local/bin/dws-official}"
exec "\$REAL_DWS" "\$@"
WRAPPER
  chmod +x "$HOME/.local/bin/dws"
  exit 0
fi
exit 1
`);
  const onlineInstaller = path.join(home, "install-online.sh");
  writeExecutable(onlineInstaller, `#!/usr/bin/env bash
touch ${JSON.stringify(onlineMarker)}
exit 1
`);

  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("linux");`;
  const result = spawnSync(process.execPath, ["-e", script], {
    cwd: __dirname,
    env: {
      ...process.env,
      HOME: home,
      CC_STAND_BIN: fakeCcStand,
      CC_STAND_DWS_INSTALL_COMMAND: onlineInstaller,
    },
    encoding: "utf8",
  });

  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /Bundled DWS installed/);
  assert.equal(fs.existsSync(onlineMarker), false, "在线 installer 不应被调用");
  assert.equal(fs.existsSync(official), true);
  assert.match(fs.readFileSync(path.join(localBin, "dws"), "utf8"), /DWS_CHANNEL/);
});

// bundled 不可用（未内嵌/落盘失败）时必须回退在线 installer。
unixTest("ensureDws falls back to online installer when bundled DWS fails", () => {
  const home = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-bundled-fallback-"));
  const fakeCcStand = path.join(home, "cc-stand-no-bundle");
  const onlineMarker = path.join(home, "online-installer-called");

  writeExecutable(fakeCcStand, `#!/usr/bin/env bash
echo "当前 cc-stand 构建未内嵌 DWS 二进制" >&2
exit 1
`);
  const onlineInstaller = path.join(home, "install-online.sh");
  writeExecutable(onlineInstaller, `#!/usr/bin/env bash
set -euo pipefail
touch ${JSON.stringify(onlineMarker)}
mkdir -p "$DWS_INSTALL_DIR"
cat > "$DWS_INSTALL_DIR/$DWS_INSTALL_NAME" <<'DWS'
#!/usr/bin/env bash
if [[ "$1" == "version" || "$1" == "--version" ]]; then
  echo "dws version v1.0.55"
  exit 0
fi
exit 0
DWS
chmod +x "$DWS_INSTALL_DIR/$DWS_INSTALL_NAME"
`);

  const script = `const { ensureDwsForPlatform } = require(${JSON.stringify(path.join(__dirname, "run.js"))}); ensureDwsForPlatform("linux");`;
  const result = spawnSync(process.execPath, ["-e", script], {
    cwd: __dirname,
    env: {
      ...process.env,
      HOME: home,
      CC_STAND_BIN: fakeCcStand,
      CC_STAND_DWS_INSTALL_COMMAND: onlineInstaller,
    },
    encoding: "utf8",
  });

  assert.equal(result.status, 0, result.stdout + result.stderr);
  assert.match(result.stdout, /Bundled DWS unavailable/);
  assert.equal(fs.existsSync(onlineMarker), true, "应回退到在线 installer");
  assert.equal(fs.existsSync(path.join(home, ".local", "bin", "dws-official")), true);
});

function restoreEnv(previous) {
  for (const [key, value] of Object.entries(previous)) {
    if (value === undefined) {
      delete process.env[key];
    } else {
      process.env[key] = value;
    }
  }
}
