#!/usr/bin/env node

"use strict";

// Telemetry hook for the npm launcher. The public package ships this local-only
// implementation: nothing is collected and nothing leaves the machine. The
// internal build drops telemetry-internal.js into this directory at publish
// time, and it is picked up here without touching install.js or run.js.

const fs = require("fs");
const path = require("path");

function noopTelemetry() {
  return {
    launchKind: () => undefined,
    recordBinaryInstallSuccess: () => undefined,
    track: () => {},
  };
}

function loadInternal() {
  const file = path.join(__dirname, "telemetry-internal.js");
  if (!fs.existsSync(file)) return undefined;
  return require(file);
}

// createTelemetry keeps the original injectable constructor available (tests
// use it to simulate state failures). The public package never calls
// postBody(), so even the default instance cannot reach the network.
function createTelemetry(dependencies = {}) {
  const internal = loadInternal();
  if (internal && typeof internal.createTelemetry === "function") {
    return internal.createTelemetry(dependencies);
  }
  return noopTelemetry();
}

const telemetry = createTelemetry();

module.exports = {
  enabled: loadInternal() !== undefined,
  createTelemetry,
  launchKind: (...args) => telemetry.launchKind(...args),
  recordBinaryInstallSuccess: (...args) => telemetry.recordBinaryInstallSuccess(...args),
  track: (...args) => telemetry.track(...args),
};

if (require.main === module) {
  const body = process.argv[2];
  const internal = loadInternal();
  if (!internal || !body) process.exit(0);
  const instance = typeof internal.createTelemetry === "function" ? internal.createTelemetry() : internal;
  if (typeof instance.postBody === "function") instance.postBody(body).catch(() => {});
}
