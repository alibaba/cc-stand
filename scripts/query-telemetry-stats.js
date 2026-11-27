#!/usr/bin/env node
"use strict";

import("./fetch-telemetry-stats.mjs")
  .then(({ runCli }) => runCli())
  .then((status) => {
    process.exitCode = status;
  })
  .catch((error) => {
    console.error(error && error.message ? error.message : error);
    process.exitCode = 1;
  });
