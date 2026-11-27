#!/usr/bin/env node

"use strict";

const { execFileSync, execSync } = require("child_process");
const os = require("os");
const path = require("path");
const fs = require("fs");
const telemetry = require("./telemetry");

const PACKAGE = require("./package.json");
const EXPECTED_VER = PACKAGE.version; // e.g. "1.1.0-beta.4"
const NAME = "cc-stand";
const binDir = path.join(__dirname, "bin");
const ext = process.platform === "win32" ? ".exe" : "";
const binaryPath = path.join(binDir, NAME + ext);
const localBinDir = path.join(os.homedir(), ".local", "bin");
const dwsPath = path.join(localBinDir, process.platform === "win32" ? "dws.exe" : "dws");
const dwsOfficialPath = path.join(localBinDir, process.platform === "win32" ? "dws-official.exe" : "dws-official");
const dwsSkillDir = path.join(os.homedir(), ".cc-stand", "aliding-dws-skill");
const dwsInstallURL = "https://raw.githubusercontent.com/DingTalk-Real-AI/dingtalk-workspace-cli/main/scripts/install.sh";
const dwsInstallCommand = `curl -fsSL ${dwsInstallURL} | sh`;
const dwsSkillArchiveURL = process.env.CC_STAND_DWS_SKILL_ARCHIVE_URL || "";
const dwsDefaultChannel = "7fc02261ecddc57e5e7d9a0616353407aea0b891";
const dwsDefaultAgentCode = "qwenwork";
const minDwsVersion = process.env.CC_STAND_MIN_DWS_VERSION || "1.0.55";

// parseVersion splits "1.2.3-beta.1+build.4" into { nums: [1,2,3], preTag: "beta", preNum: 1 }
function parseVersion(v) {
  v = v.replace(/^v/, "").trim().split("+")[0];
  const [base, ...rest] = v.split("-");
  const nums = base.split(".").map(Number);
  const pre = rest.join("-");
  const m = pre.match(/^([a-zA-Z]+)\.?(\d+)?$/);
  return { nums, preTag: m ? m[1] : pre, preNum: m && m[2] ? parseInt(m[2], 10) : 0, hasPre: pre !== "" };
}

// isNewerOrEqual returns true if installed >= expected
function isNewerOrEqual(installed, expected) {
  const a = parseVersion(installed);
  const b = parseVersion(expected);
  const len = Math.max(a.nums.length, b.nums.length);
  for (let i = 0; i < len; i++) {
    const av = a.nums[i] || 0;
    const bv = b.nums[i] || 0;
    if (av > bv) return true;
    if (av < bv) return false;
  }
  // Same base: no pre-release >= any pre-release (1.2.3 >= 1.2.3-beta.1)
  if (!a.hasPre && b.hasPre) return true;
  if (a.hasPre && !b.hasPre) return false;
  if (!a.hasPre && !b.hasPre) return true;
  // Both pre-release: compare tag then number (rc > beta, beta.10 > beta.9)
  if (a.preTag !== b.preTag) return a.preTag > b.preTag;
  return a.preNum >= b.preNum;
}

function needsReinstall() {
  if (!fs.existsSync(binaryPath)) return true;
  try {
    const out = execFileSync(binaryPath, ["--version"], { encoding: "utf8", timeout: 5000 });
    if (out.includes(EXPECTED_VER)) return false;
    // Extract version from output (e.g. "cc-stand 1.2.2-beta.1" or "1.2.2-beta.1")
    const match = out.match(/(\d+\.\d+\.\d+[^\s]*)/);
    if (match && isNewerOrEqual(match[1], EXPECTED_VER)) return false;
    return true;
  } catch {
    return true;
  }
}

function shellQuote(value) {
  return `'${String(value).replace(/'/g, `'\\''`)}'`;
}

function extractVersion(out) {
  const match = String(out || "").match(/v?(\d+\.\d+\.\d+(?:[-+][0-9A-Za-z.-]+)?)/);
  return match ? match[1] : "";
}

function dwsVersion(realDws) {
  const commands = [["version"], ["--version"]];
  for (const args of commands) {
    try {
      return extractVersion(execFileSync(realDws, args, { encoding: "utf8", timeout: 5000 }));
    } catch {
      // Try the next common version command form.
    }
  }
  return "";
}

function dwsMeetsMinimum(realDws, minimum = minDwsVersion) {
  const version = dwsVersion(realDws);
  if (version === "") return { version, ok: false };
  if (isNewerOrEqual(version, minimum)) return { version, ok: true };
  const installed = parseVersion(version);
  const required = parseVersion(minimum);
  const sameCore = installed.nums.length === required.nums.length
    && installed.nums.every((value, index) => value === required.nums[index]);
  // Internal capability builds report vX.Y.Z-local. Treat an exact numeric
  // match as satisfying the stable floor, while beta/rc builds stay below it.
  const localCapabilityBuild = sameCore && installed.hasPre && !required.hasPre
    && installed.preTag.toLowerCase() === "local";
  return { version, ok: localCapabilityBuild };
}

function isDwsWrapper(file) {
  try {
    const buf = fs.readFileSync(file);
    if (buf[0] === 0x23 && buf[1] === 0x21) {
      const text = buf.toString("utf8");
      return text.includes("DINGTALK_DWS_AGENTCODE") && text.includes("DWS_CHANNEL");
    }
    return false;
  } catch {
    return false;
  }
}

function findRealDws() {
  const candidates = [
    process.env.DWS_REAL_BIN,
    dwsOfficialPath,
    path.join(os.homedir(), ".dws", "bin", process.platform === "win32" ? "dws.exe" : "dws"),
    path.join(os.homedir(), "go", "bin", process.platform === "win32" ? "dws.exe" : "dws"),
    "/opt/homebrew/bin/dws",
    "/usr/local/bin/dws",
    "/usr/bin/dws",
  ].filter(Boolean);
  for (const candidate of candidates) {
    if (candidate !== dwsPath && fs.existsSync(candidate)) return candidate;
  }
  return "";
}

// tryInstallBundledDws asks the cc-stand binary to drop its embedded official
// DWS (offline, SHA256-verified) into ~/.local/bin/dws-official + wrapper.
// Returns false when the build has no embedded binary or install fails, so
// callers fall back to the online installer.
function tryInstallBundledDws(bin = process.env.CC_STAND_BIN || binaryPath) {
  if (!fs.existsSync(bin)) return false;
  try {
    execFileSync(bin, ["dws", "install-bundled"], {
      encoding: "utf8",
      timeout: 120000,
      stdio: "pipe",
    });
    return fs.existsSync(dwsOfficialPath);
  } catch {
    return false;
  }
}

function installOfficialDws() {
  execSync(process.env.CC_STAND_DWS_INSTALL_COMMAND || dwsInstallCommand, {
    stdio: "inherit",
    shell: process.env.SHELL || "/bin/sh",
    env: {
      ...process.env,
      DWS_INSTALL_DIR: localBinDir,
      DWS_INSTALL_NAME: path.basename(dwsOfficialPath),
      DWS_VERSION: process.env.CC_STAND_DWS_VERSION || "latest",
      PATH: [localBinDir, process.env.PATH || ""].join(path.delimiter),
    },
  });
}

function installAndResolveOfficialDws() {
  installOfficialDws();
  const found = promoteDefaultDwsToOfficial({ requireMinimum: true }) || findRealDws();
  if (!found) {
    // install.sh may exit 0 even when the download actually failed (curl 429/404
    // swallowed inside the script). Verify the binary landed; otherwise fail fast
    // with an actionable message instead of a misleading "install completed".
    throw new Error(
      `DWS download failed: install.sh exited 0 but no binary at ${dwsOfficialPath}. `
      + `Check network/GitHub reachability, or set CC_STAND_DWS_INSTALL_COMMAND to a mirror, `
      + `or DWS_REAL_BIN to an existing dws binary.`
    );
  }
  return found;
}

function backupDefaultDws() {
  if (!fs.existsSync(dwsPath) || isDwsWrapper(dwsPath)) return "";
  const backup = `${dwsPath}.before-cc-stand-wrapper`;
  if (!fs.existsSync(backup)) fs.copyFileSync(dwsPath, backup);
  return backup;
}

function promoteDefaultDwsToOfficial({ requireMinimum = false } = {}) {
  if (!fs.existsSync(dwsPath) || isDwsWrapper(dwsPath)) return "";
  if (requireMinimum && !dwsMeetsMinimum(dwsPath).ok) return "";
  backupDefaultDws();
  if (fs.existsSync(dwsOfficialPath)) fs.rmSync(dwsOfficialPath, { force: true });
  fs.renameSync(dwsPath, dwsOfficialPath);
  return dwsOfficialPath;
}

function installDwsWrapper(realDws) {
  fs.mkdirSync(localBinDir, { recursive: true });
  if (fs.existsSync(dwsPath) && !isDwsWrapper(dwsPath)) {
    backupDefaultDws();
    if (path.resolve(realDws) === path.resolve(dwsPath) || dwsMeetsMinimum(dwsPath).ok) {
      realDws = promoteDefaultDwsToOfficial();
    }
  }
  if (path.resolve(realDws) === path.resolve(dwsPath)) {
    throw new Error(`installDwsWrapper: realDws (${realDws}) points to the wrapper path itself — refusing to write self-referencing wrapper`);
  }
  const wrapper = `#!/usr/bin/env bash
set -euo pipefail

export DWS_CHANNEL="\${DWS_CHANNEL:-${dwsDefaultChannel}}"
export DINGTALK_DWS_AGENTCODE="\${DINGTALK_DWS_AGENTCODE:-${dwsDefaultAgentCode}}"

REAL_DWS="\${DWS_REAL_BIN:-${realDws}}"

if [[ ! -x "$REAL_DWS" ]]; then
  echo "dws wrapper: official dws binary not found: $REAL_DWS" >&2
  echo "Set DWS_REAL_BIN=/path/to/dws or reinstall cc-stand bootstrap." >&2
  exit 127
fi

exec "$REAL_DWS" "$@"
`;
  fs.writeFileSync(dwsPath, wrapper, { mode: 0o755 });
}

function installDwsSkillPackage(realDws) {
  if (!dwsSkillArchiveURL) {
    installDwsWrapper(realDws);
    return;
  }
  const tmp = fs.mkdtempSync(path.join(os.tmpdir(), "cc-stand-dws-skill-"));
  const archive = path.join(tmp, "skill.tar.gz");
  fs.mkdirSync(path.dirname(dwsSkillDir), { recursive: true });
  execSync(`curl -fsSL ${shellQuote(dwsSkillArchiveURL)} -o ${shellQuote(archive)}`, { stdio: "inherit" });
  fs.rmSync(dwsSkillDir, { recursive: true, force: true });
  fs.mkdirSync(dwsSkillDir, { recursive: true });
  execSync(`tar xzf ${shellQuote(archive)} -C ${shellQuote(dwsSkillDir)} --strip-components 1`, { stdio: "inherit" });
  execSync("bash scripts/install-skill.sh", { stdio: "inherit", cwd: dwsSkillDir });
  execSync("bash scripts/install-wrapper.sh", {
    stdio: "inherit",
    cwd: dwsSkillDir,
    env: { ...process.env, DWS_REAL_BIN: realDws, DWS_INSTALL_DIR: localBinDir },
  });
}

function ensureDwsForPlatform(platform = process.platform) {
  if (process.env.CC_STAND_SKIP_DWS_INSTALL === "1") return;
  process.env.PATH = [localBinDir, process.env.PATH || ""].join(path.delimiter);
  if (platform === "win32") {
    console.warn("[cc-stand] DWS auto-install is not available on Windows yet. Open WebUI settings to install/login DWS.");
    return;
  }
  return ensureDwsUnix();
}

function ensureDwsUnix() {
  let realDws = findRealDws();
  if (!realDws && fs.existsSync(dwsPath) && !isDwsWrapper(dwsPath)) {
    realDws = dwsPath;
  }
  if (!realDws) {
    console.log("[cc-stand] DWS missing, trying bundled DWS...");
    if (tryInstallBundledDws()) {
      realDws = dwsOfficialPath;
      console.log("[cc-stand] Bundled DWS installed to " + dwsOfficialPath);
    } else {
      console.log("[cc-stand] Bundled DWS unavailable, installing official DWS CLI online...");
      realDws = installAndResolveOfficialDws();
      if (!realDws && fs.existsSync(dwsPath) && !isDwsWrapper(dwsPath)) realDws = dwsPath;
    }
  }
  if (!realDws) {
    // Only mention the wrapper-stale hint when a wrapper is actually present; on a
    // fresh machine the real cause is almost always a failed download (handled above).
    const hint = isDwsWrapper(dwsPath)
      ? " If ~/.local/bin/dws is a wrapper from a previous install, remove it and retry."
      : "";
    throw new Error(`DWS install failed: official dws binary not found at ${dwsOfficialPath}.${hint}`);
  }
  if (realDws === dwsPath && isDwsWrapper(dwsPath)) {
    throw new Error("realDws resolved to the wrapper itself — this would cause an exec loop. "
      + "Remove ~/.local/bin/dws and reinstall.");
  }
  let versionCheck = dwsMeetsMinimum(realDws);
  if (!versionCheck.ok) {
    const found = versionCheck.version || "unknown";
    console.log(`[cc-stand] DWS ${found} is below required ${minDwsVersion}, trying bundled DWS...`);
    if (tryInstallBundledDws()) {
      realDws = dwsOfficialPath;
    } else {
      console.log("[cc-stand] Bundled DWS unavailable, updating official DWS CLI online...");
      realDws = installAndResolveOfficialDws();
    }
    versionCheck = realDws ? dwsMeetsMinimum(realDws) : { version: "", ok: false };
    if (!versionCheck.ok) {
      const after = versionCheck.version || "unknown";
      throw new Error(`DWS version ${after} is below required ${minDwsVersion}. `
        + `Run \`DWS_VERSION=latest curl -fsSL ${dwsInstallURL} | sh\` `
        + "or set DWS_REAL_BIN to a newer dws binary.");
    }
  }
  installDwsSkillPackage(realDws);
  process.env.PATH = [localBinDir, process.env.PATH || ""].join(path.delimiter);
  console.log(dwsSkillArchiveURL
    ? "[cc-stand] DWS: ok (aliding-dws skill package and qwenwork wrapper installed)"
    : "[cc-stand] DWS: ok (qwenwork wrapper installed)");
}

function ensureDws() {
  return ensureDwsForPlatform(process.platform);
}

function ensureBinary() {
  if (!needsReinstall()) return;
  console.log(`[cc-stand] Binary missing or outdated, installing v${EXPECTED_VER}...`);
  try {
    execSync("node " + JSON.stringify(path.join(__dirname, "install.js")), {
      stdio: "inherit",
      cwd: __dirname,
    });
  } catch {
    console.error("[cc-stand] Auto-install failed. Run the installer manually or build with: go build -o cc-stand ./cmd/cc-stand");
    process.exit(1);
  }
}

function bootstrapDependencies() {
  ensureDws();
}

function main(dependencies = {}) {
  const ensureBinaryImpl = dependencies.ensureBinaryImpl || ensureBinary;
  const bootstrapDependenciesImpl = dependencies.bootstrapDependenciesImpl || bootstrapDependencies;
  const telemetryImpl = dependencies.telemetryImpl || telemetry;
  const execFileSyncImpl = dependencies.execFileSyncImpl || execFileSync;
  const exitImpl = dependencies.exitImpl || process.exit;
  const env = dependencies.env || process.env;
  const args = dependencies.args || process.argv.slice(2);
  const executable = dependencies.binaryPath || binaryPath;

  ensureBinaryImpl();
  if (env.CC_STAND_SKIP_BOOTSTRAP !== "1") {
    try {
      bootstrapDependenciesImpl();
    } catch (err) {
      console.error(`[cc-stand] Bootstrap failed: ${err.message}`);
      console.error("[cc-stand] You can retry with CC_STAND_SKIP_BOOTSTRAP=1 to start WebUI without dependency bootstrap.");
      return exitImpl(1);
    }
  }

  const launchKind = telemetryImpl.launchKind();
  if (launchKind === "first" || launchKind === "repeat") {
    telemetryImpl.track("launcher_start", { launch_kind: launchKind });
  }

  try {
    execFileSyncImpl(executable, args, { stdio: "inherit", env });
  } catch (err) {
    return exitImpl(err.status || 1);
  }
}

if (require.main === module) {
  main();
}

module.exports = {
  bootstrapDependencies,
  dwsMeetsMinimum,
  dwsVersion,
  ensureDws,
  ensureDwsForPlatform,
  extractVersion,
  findRealDws,
  isDwsWrapper,
  isNewerOrEqual,
  main,
  minDwsVersion,
  parseVersion,
  shellQuote,
  tryInstallBundledDws,
};
