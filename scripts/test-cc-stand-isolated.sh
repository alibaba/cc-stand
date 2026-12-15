#!/bin/sh
# Deterministic tests must provide an explicit fake DWS binary. A missing
# fixture must never fall through to an installed account on the developer host.
# Read-only shims give concurrent runs the same isolation and stable Go cache inputs.
set -eu
TEST_SCRIPT_DIR=$(CDPATH= cd "$(dirname "$0")" && pwd)
PATH="$TEST_SCRIPT_DIR/test-shims:$PATH"
export PATH
"$@"
