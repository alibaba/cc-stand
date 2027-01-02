APP        := cc-stand
CMD        := ./cmd/cc-stand
DIST       := dist
INSTALL_DIR := $(HOME)/.cc-stand
INSTALL_BIN := $(INSTALL_DIR)/bin/$(APP)
INSTALL_WEB_DIST := $(INSTALL_DIR)/web-dist

VERSION := v4.0.0
COMMIT     := $(shell git rev-parse --short HEAD 2>/dev/null || echo "none")
BUILD_TIME := $(shell date -u '+%Y-%m-%dT%H:%M:%SZ')

# 构建身份：oss（公开发布）或 internal（可选内部扩展）。公开仓库默认按 oss 构建。
DISTRIBUTION ?= oss

ifeq ($(DISTRIBUTION),oss)
GO_BUILD_TAGS := ccstand_oss
endif

GO_TEST_FLAGS := $(if $(strip $(GO_BUILD_TAGS)),-tags=$(GO_BUILD_TAGS))
# Keep local runs serial. CI can overlap packages without changing in-package concurrency.
GO_TEST_PACKAGE_PARALLELISM ?= 1

LDFLAGS := -s -w \
  -X main.version=$(VERSION) \
  -X main.commit=$(COMMIT) \
  -X main.buildTime=$(BUILD_TIME) \
  -X github.com/alibaba/cc-stand/internal/distribution.Distribution=$(DISTRIBUTION)

# 发版自带 DWS：构建前由 scripts/fetch-bundled-dws.sh 按
# internal/bundledws/pinned.json 下载并校验官方 DWS 二进制（不入库），
# 再以 -tags ccstand_bundled_dws 编入产物。CC_STAND_SKIP_BUNDLED_DWS=1
# 可跳过下载（产物不含内嵌 DWS，安装路径回退在线安装）。
BUILD_TAGS := $(GO_BUILD_TAGS)
ifneq ($(CC_STAND_SKIP_BUNDLED_DWS),1)
BUILD_TAGS := $(strip $(GO_BUILD_TAGS) ccstand_bundled_dws)
BUNDLED_DWS_FLAGS := -tags "$(strip $(BUILD_TAGS))"
fetch-bundled-dws:
	scripts/fetch-bundled-dws.sh
else
fetch-bundled-dws:
	@echo "CC_STAND_SKIP_BUNDLED_DWS=1: 跳过 bundled DWS 下载（产物不含内嵌 DWS）"
BUNDLED_DWS_FLAGS := $(if $(strip $(BUILD_TAGS)),-tags "$(strip $(BUILD_TAGS))")
endif

define sign_darwin
	@if [ "$$(uname -s)" = "Darwin" ]; then \
		xattr -d com.apple.quarantine "$(1)" 2>/dev/null || true; \
		xattr -d com.apple.provenance "$(1)" 2>/dev/null || true; \
		codesign --force --sign - "$(1)" >/dev/null; \
	fi
endef

PLATFORMS := \
  linux/amd64 \
  linux/arm64 \
  darwin/amd64 \
  darwin/arm64 \
  windows/amd64 \
  windows/arm64

.PHONY: build install-runtime run start restart stop status logs clean test test-build-ci test-vet-ci test-boundary-ci test-public-boundary test-release-placeholders test-web-ci test-unit-ci test-race-ci test-coverage-ci test-integration-ci test-dws-profile-release-gate test-fast test-full test-release test-proxy-harness eval-proxy pre-test lint check-version fetch-bundled-dws release release-all web prepare-webdist desktop-prepare desktop-dev desktop-build desktop-package-mac desktop-package-mac-arm64 desktop-package-mac-x64 desktop-package-mac-universal desktop-package-win desktop-package-win-x64 desktop-dist

web:
	@if [ ! -d web/node_modules ]; then cd web && npm install; fi
	cd web && npm run build

prepare-webdist: web
	@printf '%s\n' '{"protocol":"cc-stand/web-resource-v1","version":"$(VERSION)","commit":"$(COMMIT)"}' > web/dist/.cc-stand-web-resource.json
	@rm -rf cmd/cc-stand/webdist
	@mkdir -p cmd/cc-stand/webdist
	@cp -R web/dist/. cmd/cc-stand/webdist/
	@printf '%s\n' 'placeholder for go:embed when web/dist has not been built' > cmd/cc-stand/webdist/placeholder.txt

build: prepare-webdist fetch-bundled-dws
	go build $(BUNDLED_DWS_FLAGS) -ldflags "$(LDFLAGS)" -o $(APP) $(CMD)
	$(call sign_darwin,$(APP))

install-runtime: build
	@mkdir -p "$(INSTALL_DIR)/bin"
	cp "$(APP)" "$(INSTALL_BIN)"
	$(call sign_darwin,$(INSTALL_BIN))
	rm -rf "$(INSTALL_WEB_DIST)"
	cp -R web/dist "$(INSTALL_WEB_DIST)"

desktop-prepare: build
	@mkdir -p desktop/src-tauri/resources
	cp "$(APP)" desktop/src-tauri/resources/cc-stand
	$(call sign_darwin,desktop/src-tauri/resources/cc-stand)
	rm -rf desktop/src-tauri/resources/web-dist
	cp -R web/dist desktop/src-tauri/resources/web-dist

desktop-dev: desktop-prepare
	cd desktop && STAND_SIDECAR="$(CURDIR)/desktop/src-tauri/resources/cc-stand" npm run dev

desktop-build: desktop-prepare
	cd desktop && npm install && npm run build

desktop-package-mac: desktop-prepare
	cd desktop && npm install && npm run package:mac
	$(MAKE) desktop-dist

desktop-package-win:
	@if [ "$$(go env GOOS)" != "windows" ]; then \
		echo "desktop-package-win must run on a Windows host to produce NSIS/MSI installers; current host: $$(go env GOOS)"; \
		exit 2; \
	fi
	$(MAKE) desktop-prepare
	cd desktop && npm install && npm run package:win
	$(MAKE) desktop-dist

desktop-package-mac-arm64: desktop-prepare
	cd desktop && npm install && npm run package:mac:arm64
	$(MAKE) desktop-dist

desktop-package-mac-x64: desktop-prepare
	cd desktop && npm install && npm run package:mac:x64
	$(MAKE) desktop-dist

desktop-package-mac-universal: desktop-prepare
	cd desktop && npm install && npm run package:mac:universal
	$(MAKE) desktop-dist

desktop-package-win-x64:
	@if [ "$$(go env GOOS)" != "windows" ]; then \
		echo "desktop-package-win-x64 must run on a Windows host to produce NSIS/MSI installers; current host: $$(go env GOOS)"; \
		exit 2; \
	fi
	$(MAKE) desktop-prepare
	cd desktop && npm install && npm run package:win:x64
	$(MAKE) desktop-dist

desktop-dist:
	@mkdir -p "$(DIST)/desktop/$(VERSION)"
	@if [ -d desktop/src-tauri/target ]; then \
		find desktop/src-tauri/target -path '*/bundle/*' -type f \( -name '*.dmg' -o -name '*.msi' -o -name '*.exe' \) -exec cp {} "$(DIST)/desktop/$(VERSION)/" \; ; \
	fi
	@printf '%s\n' '{"version":"$(VERSION)","notes":"cc-stand Desktop $(VERSION)","pub_date":"$(BUILD_TIME)","downloads":{}}' > "$(DIST)/desktop/$(VERSION)/latest.json"
	@if ls "$(DIST)/desktop/$(VERSION)"/* >/dev/null 2>&1; then \
		(cd "$(DIST)/desktop/$(VERSION)" && shasum -a 256 * > checksums.txt); \
	fi

run: build
	./$(APP)

start: install-runtime
	CC_STAND_BIN="$(INSTALL_BIN)" CC_STAND_WEB_DIST="$(INSTALL_WEB_DIST)" deploy/install-launchd.sh install

restart: install-runtime
	CC_STAND_BIN="$(INSTALL_BIN)" CC_STAND_WEB_DIST="$(INSTALL_WEB_DIST)" deploy/install-launchd.sh install

stop:
	deploy/install-launchd.sh uninstall

status:
	deploy/install-launchd.sh status

logs:
	tail -f "$$HOME/Library/Logs/cc-stand.log"

clean:
	rm -f $(APP)
	rm -rf $(DIST)

CC_STAND_BUILD_PACKAGES := \
	./a2a \
	./agent/acpsession \
	./agent/antigravity \
	./agent/claudecode \
	./agent/codex \
	./agent/cursor \
	./agent/deepseek \
	./agent/hermes \
	./agent/kimi \
	./agent/openclaw \
	./agent/opencode \
	./agent/pi \
	./agent/qoder \
	./agent/qwen \
	./agent/qwenwork \
	./agent/runtime \
	./agent/traecli \
	./bridge \
	./bridge/checkpoint \
	./bridge/dispatch \
	./bridge/eventinbox \
	./bridge/heartbeat \
	./bridge/tree \
	./cmd/cc-stand \
	./cmd/cc-stand/tui \
	./dingconfig \
	./platform/linkedin \
	./platform/wechatcli \
	./platform/wechatcli/imagefile \
	./platform/wechatcli/videofile \
	./internal/bundledws \
	./internal/childproc \
	./internal/cliio \
	./internal/cliresolve \
	./internal/distribution \
	./internal/issue \
	./internal/oneshotcli \
	./internal/owner \
	./internal/privatefile \
	./internal/procgroup \
	./internal/semver \
	./internal/textutil \
	./platform \
	./platform/dingtalkdws \
	./platform/gmail \
	./platform/larkcli \
	./platform/slackcli

CC_STAND_TEST_PACKAGES := $(CC_STAND_BUILD_PACKAGES) ./deploy ./internal/acptest ./platform/gmail/gmailtest ./platform/pluginrpc
ifneq ($(GO_TEST_PACKAGE_PARALLELISM),1)
# Start the longest suite first so the other worker can run the adapters alongside it.
CC_STAND_TEST_PACKAGES := $(filter ./bridge,$(CC_STAND_TEST_PACKAGES)) $(filter-out ./bridge,$(CC_STAND_TEST_PACKAGES))
endif

CC_STAND_TEST_PACKAGES += ./internal/hookdiag ./internal/unipiletest ./internal/wxresident

pre-test: test-boundary-ci test-public-boundary test-release-placeholders test-build-ci test-vet-ci test-web-ci

# Compile every package in the supported cc-stand product surface.
test-build-ci:
	go build $(GO_TEST_FLAGS) $(CC_STAND_BUILD_PACKAGES)

# Run static analysis over the same explicit package boundary.
test-vet-ci:
	go vet $(GO_TEST_FLAGS) $(CC_STAND_TEST_PACKAGES)

# Reject reintroduction of the removed legacy product surface.
test-boundary-ci:
	scripts/check-cc-stand-boundary.sh

# Reject internal-only endpoints, identities and artifacts in the public tree.
test-public-boundary:
	scripts/check-public-boundary.sh
	python3 scripts/check-public-boundary.test.py

# Every copy of the public repo slug must equal internal/distribution.DefaultRepoSlug.
test-release-placeholders:
	scripts/check-release-placeholders.sh

# Web control-plane tests: vitest plus the guards under web/scripts — notably
# inbox-status-parity.test.mjs, which derives the open-status set from
# bridge/types.go and asserts the TypeScript isOpenItem whitelist equals it.
# Both `make pre-test` / `make test-full` and `.github/workflows/ci.yml` run it.
#
# Resolution must match CI: the repo locks pnpm (web/pnpm-lock.yaml; no
# package-lock.json is tracked — the root .gitignore ignores it), and an
# npm-resolved tree has been observed to fail four unrelated jsdom tests against
# vitest's 5s default timeout. Missing dependencies fail loudly instead of
# skipping: a guard that silently does not run is the same false promise as a
# guard that does not exist.
test-web-ci:
	@if [ ! -d web/node_modules ]; then \
		echo "test-web-ci: web/node_modules 缺失；先跑 'cd web && pnpm install --frozen-lockfile'（本地回退：npm install）" >&2; \
		exit 1; \
	fi
	@if command -v pnpm >/dev/null 2>&1; then \
		cd web && pnpm test; \
	else \
		echo "test-web-ci: pnpm 不可用，回退 npm；仓库锁文件是 pnpm-lock.yaml，解析差异可能让无关的 jsdom 测试超时" >&2; \
		cd web && npm test; \
	fi

# Deterministic cc-stand unit gate used by CI.
test-unit-ci:
	scripts/test-cc-stand-isolated.sh go test $(GO_TEST_FLAGS) -p $(GO_TEST_PACKAGE_PARALLELISM) -timeout=25m $(CC_STAND_TEST_PACKAGES)

test-race-ci:
	scripts/test-cc-stand-isolated.sh go test $(GO_TEST_FLAGS) -race -p $(GO_TEST_PACKAGE_PARALLELISM) -timeout=30m $(CC_STAND_TEST_PACKAGES)

test-coverage-ci:
	scripts/test-cc-stand-isolated.sh go test $(GO_TEST_FLAGS) -p $(GO_TEST_PACKAGE_PARALLELISM) -timeout=25m -coverpkg=./... $(CC_STAND_TEST_PACKAGES) -coverprofile=coverage.out -covermode=atomic

# Real cc-stand process/API integration gate with fake DWS and isolated data.
test-integration-ci:
	go test -count=1 -tags='integration $(GO_BUILD_TAGS)' ./tests/ccstand/integration

# Release-blocking regression for malformed DWS primary selectors. It asserts
# both the parser contract and process-level fail-closed behavior before any
# message read/write command is allowed to reach DWS.
test-dws-profile-release-gate:
	go test $(GO_TEST_FLAGS) -count=1 ./platform/dingtalkdws -run '^Test(PrimaryProfileCorpID|ConfiguredProfilesPrimaryProfileCompatibility)$$'
	go test -count=1 -tags='integration $(GO_BUILD_TAGS)' ./tests/ccstand/integration -run '^TestPollOnceRejectsMalformedPrimarySelectorBeforeMessageIO$$'

test-fast: test-boundary-ci test-public-boundary test-release-placeholders test-unit-ci

test-full: pre-test test-unit-ci test-race-ci test-integration-ci

test-release: test-full test-dws-profile-release-gate

test: test-unit-ci

# Deterministic conversation-episode, TurnCommit, CAS, delivery and CLI gate.
test-proxy-harness:
	go test -race ./bridge ./cmd/cc-stand -run 'Test(ProxyEpisodeScenarios|ProxyReactionOnlyScenarios|ProxyRoundsShareOneActiveTurn|ReplyCommandScenario|ExecutionResultRoundPreserves|ExecutionResultsFromTwoOrigins|ExecutionResultDoesNotContaminate|ExecutionResultFlushDoesNotWake|FlushSeparatesConversationInput|ConcurrentExecuteCallbacksBothDelivered|CompleteExternalExecuteKeepsActiveOrigin|ProcessRoundAutoReplyThenExecuteCompleteCreatesNewRound|StalePlanCanReplyA|ManualReplyAndProxyPlan|BeginExternalExecuteRequiresCurrent|ExecuteForegroundStreamsEventsAndReportsResult|ExecuteDetachStartsForegroundChild|.*ActionPlan.*|.*TurnCommit.*|InternalAct)' -count=1

# Opt-in real Codex Proxy replay. Uses a temporary recorder server and approval
# policy, so no DingTalk message is sent. Override REPEAT for stability runs.
REPEAT ?= 1
eval-proxy:
	CC_STAND_MODEL_REPLAY=1 go test ./bridge -run '^TestProxyModelReplay' -count=$(REPEAT) -v

lint:
	golangci-lint run ./...

check-version:
	scripts/check-version.sh

release-all: check-version prepare-webdist fetch-bundled-dws clean
	@mkdir -p $(DIST)
	@$(foreach platform,$(PLATFORMS), \
		$(eval GOOS   := $(word 1,$(subst /, ,$(platform)))) \
		$(eval GOARCH := $(word 2,$(subst /, ,$(platform)))) \
		$(eval EXT    := $(if $(filter windows,$(GOOS)),.exe,)) \
		$(eval OUT    := $(DIST)/$(APP)-$(VERSION)-$(GOOS)-$(GOARCH)$(EXT)) \
		echo "Building $(OUT)" && \
		GOOS=$(GOOS) GOARCH=$(GOARCH) CGO_ENABLED=0 \
			go build $(BUNDLED_DWS_FLAGS) -ldflags "$(LDFLAGS)" -o $(OUT) $(CMD) && \
	) true
	@echo "Packaging archives..."
	@cd $(DIST) && for f in $(APP)-*; do \
		case "$$f" in \
			*.tar.gz|*.zip) continue ;; \
			*.exe) zip "$${f%.exe}.zip" "$$f" ;; \
			*)     tar czf "$$f.tar.gz" "$$f" ;; \
		esac; \
	done
	@cd $(DIST) && sha256sum * > checksums.txt
	@echo "Done. Binaries and archives in $(DIST)/"

release: check-version prepare-webdist fetch-bundled-dws
	@if [ -z "$(TARGET)" ]; then \
		echo "Usage: make release TARGET=linux/amd64"; \
		echo "Available: $(PLATFORMS)"; \
		exit 1; \
	fi
	@mkdir -p $(DIST)
	$(eval GOOS   := $(word 1,$(subst /, ,$(TARGET))))
	$(eval GOARCH := $(word 2,$(subst /, ,$(TARGET))))
	$(eval EXT    := $(if $(filter windows,$(GOOS)),.exe,))
	$(eval OUT    := $(DIST)/$(APP)-$(VERSION)-$(GOOS)-$(GOARCH)$(EXT))
	GOOS=$(GOOS) GOARCH=$(GOARCH) CGO_ENABLED=0 \
		go build $(BUNDLED_DWS_FLAGS) -ldflags "$(LDFLAGS)" -o $(OUT) $(CMD)
	@echo "Built: $(OUT)"
