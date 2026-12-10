#!/usr/bin/env node

"use strict";

const { execSync } = require("child_process");
const fs = require("fs");
const path = require("path");
const https = require("https");
const http = require("http");
const zlib = require("zlib");
const telemetry = require("./telemetry");

const PACKAGE = require("./package.json");
const VERSION = `v${PACKAGE.version}`;
const NAME = "cc-stand";

// Public release channel: GitHub Releases (tag = vX.Y.Z).
// Must match internal/distribution.DefaultRepoSlug —
// scripts/check-release-placeholders.sh fails the build when they drift.
const DEFAULT_RELEASE_BASE_URL = "https://github.com/alibaba/cc-stand/releases/download";

const PLATFORM_MAP = {
  darwin: "darwin",
  linux: "linux",
  win32: "windows",
};

const ARCH_MAP = {
  x64: "amd64",
  arm64: "arm64",
};

function getPlatformInfo(runtimePlatform = process.platform, runtimeArch = process.arch) {
  const platform = PLATFORM_MAP[runtimePlatform];
  const arch = ARCH_MAP[runtimeArch];
  if (!platform || !arch) {
    throw new Error(
      `Unsupported platform: ${runtimePlatform}/${runtimeArch}. ` +
        `Supported: linux/darwin/windows x64/arm64`
    );
  }
  const ext = platform === "windows" ? ".zip" : ".tar.gz";
  const filename = `${NAME}-${VERSION}-${platform}-${arch}${ext}`;
  return { platform, arch, ext, filename };
}

function getDownloadURLs(filename) {
  const base = process.env.CC_STAND_BINARY_BASE_URL || DEFAULT_RELEASE_BASE_URL;
  return [`${base.replace(/\/$/, "")}/${VERSION}/${filename}`];
}

function fetch(url, redirects = 5) {
  return new Promise((resolve, reject) => {
    if (redirects <= 0) return reject(new Error("Too many redirects"));
    const mod = url.startsWith("https") ? https : http;
    mod
      .get(url, { headers: { "User-Agent": "cc-stand-npm" } }, (res) => {
        if (res.statusCode >= 300 && res.statusCode < 400 && res.headers.location) {
          return resolve(fetch(res.headers.location, redirects - 1));
        }
        if (res.statusCode !== 200) {
          res.resume();
          return reject(new Error(`HTTP ${res.statusCode} for ${url}`));
        }
        const chunks = [];
        res.on("data", (c) => chunks.push(c));
        res.on("end", () => resolve(Buffer.concat(chunks)));
        res.on("error", reject);
      })
      .on("error", reject);
  });
}

async function download(urls) {
  for (const url of urls) {
    try {
      console.log(`[cc-stand] Downloading from ${url}`);
      const data = await fetch(url);
      console.log(`[cc-stand] Downloaded ${(data.length / 1024 / 1024).toFixed(1)} MB`);
      return data;
    } catch (err) {
      console.warn(`[cc-stand] Failed: ${err.message}, trying next source...`);
    }
  }
  throw new Error(
    `[cc-stand] Could not download binary from any source.\n` +
      `  Tried: ${urls.join(", ")}\n` +
      `  You can download manually from ${DEFAULT_RELEASE_BASE_URL}/${VERSION}/`
  );
}

function extractTarGz(buffer, destDir, binaryName) {
  const tmpFile = path.join(destDir, "_tmp.tar.gz");
  fs.writeFileSync(tmpFile, buffer);
  try {
    execSync(`tar xzf "${tmpFile}" -C "${destDir}"`, { stdio: "pipe" });
  } finally {
    fs.unlinkSync(tmpFile);
  }
  const extracted = fs.readdirSync(destDir).find((f) => f.startsWith(NAME) && !f.endsWith(".tar.gz"));
  if (extracted && extracted !== binaryName) {
    fs.renameSync(path.join(destDir, extracted), path.join(destDir, binaryName));
  }
}

function extractZip(buffer, destDir, binaryName) {
  const tmpFile = path.join(destDir, "_tmp.zip");
  fs.writeFileSync(tmpFile, buffer);
  try {
    try {
      execSync(`unzip -o "${tmpFile}" -d "${destDir}"`, { stdio: "pipe" });
    } catch {
      execSync(`powershell -Command "Expand-Archive -Force '${tmpFile}' '${destDir}'"`, {
        stdio: "pipe",
      });
    }
  } finally {
    try { fs.unlinkSync(tmpFile); } catch {}
  }
  const extracted = fs.readdirSync(destDir).find((f) => f.startsWith(NAME) && f.endsWith(".exe"));
  if (extracted && extracted !== binaryName) {
    fs.renameSync(path.join(destDir, extracted), path.join(destDir, binaryName));
  }
}

// parseVersion splits "1.2.3-beta.1" into { nums: [1,2,3], preTag: "beta", preNum: 1 }
function parseVersion(v) {
  v = v.replace(/^v/, "").trim();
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
  if (!a.hasPre && b.hasPre) return true;
  if (a.hasPre && !b.hasPre) return false;
  if (!a.hasPre && !b.hasPre) return true;
  // Both pre-release: compare tag then number (rc > beta, beta.10 > beta.9)
  if (a.preTag !== b.preTag) return a.preTag > b.preTag;
  return a.preNum >= b.preNum;
}

async function installBinary(dependencies = {}) {
  const fsImpl = dependencies.fsImpl || fs;
  const execSyncImpl = dependencies.execSyncImpl || execSync;
  const downloadImpl = dependencies.downloadImpl || download;
  const extractTarGzImpl = dependencies.extractTarGzImpl || extractTarGz;
  const extractZipImpl = dependencies.extractZipImpl || extractZip;
  const telemetryImpl = dependencies.telemetryImpl || telemetry;
  const rootDir = dependencies.rootDir || __dirname;
  const { platform, arch, ext, filename } = getPlatformInfo(
    dependencies.platform || process.platform,
    dependencies.arch || process.arch
  );
  console.log(`[cc-stand] Platform: ${platform}/${arch}`);

  const binDir = path.join(rootDir, "bin");
  fsImpl.mkdirSync(binDir, { recursive: true });

  const binaryName = platform === "windows" ? `${NAME}.exe` : NAME;
  const binaryPath = path.join(binDir, binaryName);
  const replacingExistingBinary = fsImpl.existsSync(binaryPath);

  if (replacingExistingBinary) {
    try {
      const out = execSyncImpl(`"${binaryPath}" --version`, { encoding: "utf8", timeout: 5000 });
      const expectedVer = VERSION.slice(1); // remove leading "v"
      if (out.includes(expectedVer)) {
        console.log(`[cc-stand] Binary ${VERSION} already installed, skipping.`);
        return;
      }
      // Don't downgrade: if existing binary is newer, keep it
      const match = out.match(/(\d+\.\d+\.\d+[^\s]*)/);
      if (match && isNewerOrEqual(match[1], expectedVer)) {
        console.log(`[cc-stand] Binary ${match[1]} is newer than ${VERSION}, skipping.`);
        return;
      }
      console.log(`[cc-stand] Existing binary is outdated, upgrading to ${VERSION}...`);
      fsImpl.unlinkSync(binaryPath);
    } catch {
      console.log(`[cc-stand] Replacing existing binary with ${VERSION}...`);
      fsImpl.unlinkSync(binaryPath);
    }
  }

  const urls = getDownloadURLs(filename);
  const data = await downloadImpl(urls);

  if (ext === ".tar.gz") {
    extractTarGzImpl(data, binDir, binaryName);
  } else {
    extractZipImpl(data, binDir, binaryName);
  }

  if (!fsImpl.existsSync(binaryPath)) {
    throw new Error(`[cc-stand] Archive extraction did not produce ${binaryName}`);
  }

  if (platform !== "windows") {
    fsImpl.chmodSync(binaryPath, 0o755);
  }

  if (platform === "darwin") {
    try {
      execSyncImpl(`xattr -d com.apple.quarantine "${binaryPath}"`, { stdio: "pipe" });
      console.log(`[cc-stand] Removed macOS quarantine attribute`);
    } catch {
      // xattr fails if the attribute doesn't exist, which is fine
    }
  }

  const installEvent = telemetryImpl.recordBinaryInstallSuccess(
    VERSION.slice(1),
    replacingExistingBinary
  );
  if (installEvent) telemetryImpl.track(installEvent);
  console.log(`[cc-stand] Installed to ${binaryPath}`);
}

if (require.main === module) {
  installBinary().catch((err) => {
    console.error(err.message);
    console.error(
      "[cc-stand] Installation failed. You can install manually:\n" +
        `  ${DEFAULT_RELEASE_BASE_URL}/${VERSION}/`
    );
    process.exit(1);
  });
} else {
  module.exports = { installBinary };
}
