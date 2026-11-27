# Third Party Notices

cc-stand contains code and design lineage derived from `chenhg5/cc-connect`.
The legacy executable, generic bot platforms, TOML configuration, and other unused product-surface
code were removed; this notice remains applicable to the retained derived runtime and Agent adapter
portions in `agent/runtime/` and selected `agent/*` packages. The old `core/` and upstream module
identity have been removed; this records code lineage, not a runtime dependency.

## cc-connect

- Upstream project: `chenhg5/cc-connect`
- Upstream repository: https://github.com/chenhg5/cc-connect
- Upstream license notice: MIT License, as stated in the upstream README
- Verification when this notice was added: the upstream README listed
  `MIT License`; no standalone upstream license file was present in the checked
  repository contents used for verification

The cc-connect-derived portions remain subject to the upstream MIT license notice.
cc-stand's own combined distribution is licensed as Apache-2.0; see
[`LICENSE`](LICENSE).

## acp-go-sdk

- Component: `github.com/coder/acp-go-sdk` v0.13.5
- Upstream repository: https://github.com/coder/acp-go-sdk
- Copyright: 2025 Coder Technologies, Inc.
- License: Apache License 2.0

cc-stand uses this direct Go dependency as the typed ACP v1 transport for the
Hermes, OpenCode, OpenClaw, and Qoder adapters through `agent/acpsession`. The component remains subject to its upstream Apache-2.0
license; the full license text is also available in this repository's
[`LICENSE`](LICENSE).

## Pi Coding Agent

- Component: `@earendil-works/pi-coding-agent`
- Upstream repository: https://github.com/earendil-works/pi
- Copyright: 2025 Mario Zechner
- License: MIT

cc-stand starts the separately installed Pi CLI as an external process and does
not bundle the CLI or its Node.js dependencies. Pi remains subject to the
following upstream license:

MIT License

Copyright (c) 2025 Mario Zechner

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## MIT License Notice for cc-connect-Derived Portions

MIT License

Copyright (c) cc-connect contributors

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in all
copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE
SOFTWARE.

## option-ext

- Component: `option-ext` 0.2.0 (Rust crate, resolved in `desktop/src-tauri/Cargo.lock`)
- Upstream registry: https://crates.io/crates/option-ext
- License: Mozilla Public License 2.0 (MPL-2.0)

option-ext is a transitive Rust dependency of the desktop (Tauri) build.
MPL-2.0 is a file-level copyleft license; the MPL-2.0 licensed files remain
under MPL-2.0 and are compatible for distribution alongside Apache-2.0 code.
The corresponding source is available from crates.io.

## Bundled DWS CLI binaries (release artifacts)

cc-stand release artifacts for `linux/amd64`, `darwin/arm64`, `windows/amd64`
and `windows/arm64` embed the official DWS binary from
`DingTalk-Real-AI/dingtalk-workspace-cli`, pinned with SHA256 checksums in
`internal/bundledws/pinned.json` and downloaded at release build time by
`scripts/fetch-bundled-dws.sh` (tarball on unix, `dws.exe` inside the official
zip on Windows).

- Upstream repository: https://github.com/DingTalk-Real-AI/dingtalk-workspace-cli
- Upstream license: Apache License 2.0 (as stated in the upstream release
  assets and installer scripts)
- On unix the embedded binaries are installed to `~/.local/bin/dws-official`
  only when the local `dws` is missing or below the cc-stand minimum version.
  On Windows the embedded `dws.exe` is installed to the configured bin path
  (default `~/.local/bin/dws.exe`) under the same missing/below-minimum rule.
