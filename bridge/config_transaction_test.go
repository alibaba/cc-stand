package bridge

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
)

// writeConfigFakeDWS 写一个记录调用并应答 profile list / get-self 的假 dws。
// profileListJSON 为空时 profile list 失败退出。不访问真实 DWS。
func writeConfigFakeDWS(t *testing.T, path, callLog, profileListJSON string) {
	t.Helper()
	logLine := ""
	if callLog != "" {
		logLine = fmt.Sprintf("echo \"$1 $2 $3\" >> %q\n", callLog)
	}
	profileBranch := "echo 'dws profile list failed' >&2\nexit 1"
	if profileListJSON != "" {
		profileBranch = fmt.Sprintf("printf '%%s' %q\nexit 0", profileListJSON)
	}
	script := "#!/bin/sh\n" + logLine +
		"if [ \"$1\" = \"profile\" ] && [ \"$2\" = \"list\" ]; then\n" +
		profileBranch + "\nfi\n" +
		"if [ \"$1\" = \"contact\" ] && [ \"$3\" = \"get-self\" ]; then\n" +
		"printf '%s' '{\"result\":[{\"orgEmployeeModel\":{\"orgUserName\":\"Test owner\",\"nick\":\"Owner\",\"userId\":\"owner\",\"openId\":\"owner-open\"}}]}'\nexit 0\nfi\n" +
		"printf '{\"messages\":[]}'\nexit 0\n"
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
}

func configETagViaGet(t *testing.T, server *Server) (string, []byte) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("GET /api/config missing ETag header")
	}
	return etag, rec.Body.Bytes()
}

func putFullConfig(t *testing.T, server *Server, ifMatch string, body []byte) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPut, "/api/config", bytes.NewReader(body))
	if ifMatch != "" {
		req.Header.Set("If-Match", ifMatch)
	}
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	return rec
}

func newConfigTransactionFixture(t *testing.T) (*Server, *Engine, string, *Store) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)
	return server, engine, configPath, store
}

// ETag 是纯内容 hash：配置从同一份 YAML 重新加载（模拟重启）后必须
// 得到相同 ETag，不依赖启动时间戳或进程内计数，因此不存在重启碰撞。
func TestConfigETagIsContentHashStableAcrossRestart(t *testing.T) {
	serverA, engineA, configPath, storeA := newConfigTransactionFixture(t)
	etagA, _ := configETagViaGet(t, serverA)
	if err := dingconfig.Save(configPath, engineA.Config()); err != nil {
		t.Fatal(err)
	}
	// 释放 data-dir 排他锁，模拟进程退出后重启。
	if err := storeA.Close(); err != nil {
		t.Fatal(err)
	}

	restarted, err := dingconfig.Load(configPath)
	if err != nil {
		t.Fatal(err)
	}
	store, err := NewStore(restarted.Runtime.DataDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	serverB := mustNewServer(t, configPath, restarted, NewEngine(restarted, store))
	etagB, _ := configETagViaGet(t, serverB)

	if etagA != etagB {
		t.Fatalf("same config produced different ETags across restart: %s vs %s", etagA, etagB)
	}
	if !strings.HasPrefix(etagA, `"`) || !strings.HasSuffix(etagA, `"`) {
		t.Fatalf("ETag %q is not a strong quoted validator", etagA)
	}
}

// 整份 PUT 缺失 If-Match 必须 428 fail closed，磁盘不落任何文件。
func TestConfigPutWithoutIfMatchReturns428(t *testing.T) {
	server, engine, configPath, _ := newConfigTransactionFixture(t)
	_, body := configETagViaGet(t, server)

	rec := putFullConfig(t, server, "", body)

	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("status = %d, want 428; body = %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("config file should not be written on missing If-Match, stat err = %v", err)
	}
	if got := engine.Config().GlobalReplyRules; got != "" {
		t.Fatalf("memory config changed despite 428: %q", got)
	}
}

// If-Match:* 不构成无条件写许可，必须按冲突 fail closed。
func TestConfigPutWildcardIfMatchRejected(t *testing.T) {
	server, _, configPath, _ := newConfigTransactionFixture(t)
	_, body := configETagViaGet(t, server)

	rec := putFullConfig(t, server, "*", body)

	if rec.Code == http.StatusOK {
		t.Fatalf("If-Match:* must not be accepted as unconditional write; body = %s", rec.Body.String())
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("config file should not be written for wildcard If-Match, stat err = %v", err)
	}
}

// 压缩代理会把强 ETag 弱化为 W/"<同一 hash>"。仅这一种同 hash 的弱化值
// 被配置 CAS 接受；其他弱校验器、*、列表、畸形值仍必须拒绝。
func TestIfMatchSatisfiedWeakProxyHashCompatibility(t *testing.T) {
	current := `"` + strings.Repeat("a", 64) + `"`
	other := `"` + strings.Repeat("b", 64) + `"`
	cases := []struct {
		name   string
		header string
		want   bool
	}{
		{"strong exact", current, true},
		{"weak same hash", "W/" + current, true},
		{"weak other hash", "W/" + other, false},
		{"weak uppercase hash", `W/"` + strings.Repeat("A", 64) + `"`, false},
		{"weak malformed short", `W/"deadbeef"`, false},
		{"double weak", "W/W/" + current, false},
		{"weak list", "W/" + current + "," + current, false},
		{"wildcard", "*", false},
		{"strong list", current + "," + current, false},
		{"empty", "  ", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := ifMatchSatisfied(tc.header, current); got != tc.want {
				t.Fatalf("ifMatchSatisfied(%q) = %v, want %v", tc.header, got, tc.want)
			}
		})
	}
}

// Devix gzip 代理场景：用同 hash 的弱化 ETag 首次保存必须直接成功。
func TestConfigPutWeakProxyETagSameContentAccepted(t *testing.T) {
	server, engine, _, _ := newConfigTransactionFixture(t)
	etag, body := configETagViaGet(t, server)

	var cfg dingconfig.Config
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.GlobalReplyRules = "弱化 ETag 保存"
	next, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, "W/"+etag, next)
	if rec.Code != http.StatusOK {
		t.Fatalf("weak same-hash put status = %d, want 200; body = %s", rec.Code, rec.Body.String())
	}
	if got := engine.Config().GlobalReplyRules; got != "弱化 ETag 保存" {
		t.Fatalf("weak same-hash put did not apply, got %q", got)
	}
}

// 弱化但不同 hash（含过期版本）仍然 409，且内存/磁盘保持当前版本。
func TestConfigPutWeakProxyETagStaleOrDifferentRejected(t *testing.T) {
	server, engine, configPath, _ := newConfigTransactionFixture(t)
	etag, body := configETagViaGet(t, server)

	var cfg dingconfig.Config
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.GlobalReplyRules = "不应落盘"
	next, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}

	for name, header := range map[string]string{
		"different hash": `W/"` + strings.Repeat("b", 64) + `"`,
		"malformed":      `W/"not-a-sha256"`,
		"wildcard":       "*",
		"list":           "W/" + etag + "," + etag,
	} {
		t.Run(name, func(t *testing.T) {
			rec := putFullConfig(t, server, header, next)
			if rec.Code != http.StatusConflict {
				t.Fatalf("status = %d, want 409; body = %s", rec.Code, rec.Body.String())
			}
			if got := engine.Config().GlobalReplyRules; got != "" {
				t.Fatalf("memory config changed on rejected weak request: %q", got)
			}
			if _, err := os.Stat(configPath); !os.IsNotExist(err) {
				t.Fatalf("config file should not be written on rejected weak request, stat err = %v", err)
			}
		})
	}

	// 成功提交后，旧版本的弱化值也必须失效（不能把过期内容当当前版本）。
	var apply dingconfig.Config
	if err := json.Unmarshal(body, &apply); err != nil {
		t.Fatal(err)
	}
	apply.GlobalReplyRules = "先提交"
	first, err := json.Marshal(&apply)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, "W/"+etag, first); rec.Code != http.StatusOK {
		t.Fatalf("first weak put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	apply.GlobalReplyRules = "过期弱化值不应覆盖"
	stale, err := json.Marshal(&apply)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, "W/"+etag, stale)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale weak put status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	if got := engine.Config().GlobalReplyRules; got != "先提交" {
		t.Fatalf("stale weak put overwrote current config: %q", got)
	}
}

// 两个客户端拿同一 ETag：A 保存成功后，B 的过期 ETag PUT 必须 409，
// 且响应头与 body 都携带当前强 ETag 和当前配置。
func TestConfigPutStaleETagReturns409WithCurrentConfigAndETag(t *testing.T) {
	server, _, _, _ := newConfigTransactionFixture(t)
	etagV1, body := configETagViaGet(t, server)

	var cfgA dingconfig.Config
	if err := json.Unmarshal(body, &cfgA); err != nil {
		t.Fatal(err)
	}
	cfgA.GlobalReplyRules = "client-A 规则"
	bodyA, err := json.Marshal(&cfgA)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etagV1, bodyA); rec.Code != http.StatusOK {
		t.Fatalf("A put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	etagV2, _ := configETagViaGet(t, server)
	if etagV2 == etagV1 {
		t.Fatal("ETag did not advance after successful commit")
	}

	var cfgB dingconfig.Config
	if err := json.Unmarshal(body, &cfgB); err != nil {
		t.Fatal(err)
	}
	cfgB.GlobalReplyRules = "client-B 规则"
	bodyB, err := json.Marshal(&cfgB)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, etagV1, bodyB)
	if rec.Code != http.StatusConflict {
		t.Fatalf("stale put status = %d, want 409; body = %s", rec.Code, rec.Body.String())
	}
	if got := rec.Header().Get("ETag"); got != etagV2 {
		t.Fatalf("409 response header ETag = %q, want current %q", got, etagV2)
	}
	var conflict struct {
		Error  string            `json:"error"`
		ETag   string            `json:"etag"`
		Config dingconfig.Config `json:"config"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &conflict); err != nil {
		t.Fatalf("decode 409 body: %v; body = %s", err, rec.Body.String())
	}
	if conflict.ETag != etagV2 {
		t.Fatalf("409 body etag = %q, want current %q", conflict.ETag, etagV2)
	}
	if conflict.Config.GlobalReplyRules != "client-A 规则" {
		t.Fatalf("409 body config should be the current committed config, got %q", conflict.Config.GlobalReplyRules)
	}
}

// 成功 PUT 后响应头 ETag 与再次 GET 的 ETag 一致，且内容生效。
func TestConfigPutSuccessAdvancesETag(t *testing.T) {
	server, engine, _, _ := newConfigTransactionFixture(t)
	etagV1, body := configETagViaGet(t, server)

	var cfg dingconfig.Config
	if err := json.Unmarshal(body, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.GlobalExecutionRules = "新的全局执行规则"
	next, err := json.Marshal(&cfg)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, etagV1, next)
	if rec.Code != http.StatusOK {
		t.Fatalf("put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	putETag := rec.Header().Get("ETag")
	if putETag == "" || putETag == etagV1 {
		t.Fatalf("put response ETag = %q, want fresh value different from %q", putETag, etagV1)
	}
	etagAfter, _ := configETagViaGet(t, server)
	if putETag != etagAfter {
		t.Fatalf("put ETag %q does not match subsequent GET %q", putETag, etagAfter)
	}
	if got := engine.Config().GlobalExecutionRules; got != "新的全局执行规则" {
		t.Fatalf("committed config not visible in engine: %q", got)
	}
}

// 无关字段保存（profile selector 未变化）零 DWS 调用；变化对照组会调用。
func TestUnrelatedConfigSaveMakesZeroDWSCalls(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	callLog := filepath.Join(dir, "calls.log")
	writeConfigFakeDWS(t, bin, callLog, `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"},{"corpId":"corp-s","corpName":"Secondary","status":"active"}]}`)

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": bin, "discover_profiles": true}
	cfg.Platforms["dingtalkdws"] = platformCfg
	source := dingconfig.SourceConfig{Type: "group", Target: "cid-s", Profile: "corp-s"}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{{ID: deriveSubscriptionID(source), Platform: "dingtalkdws", Source: source}}
	cfg.ApplyDefaults()

	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)
	// 启动期规范化的 DWS 调用不计入保存窗口。
	_ = os.Remove(callLog)

	etag, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	next.GlobalReplyRules = "无关字段修改"
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag, nextBody); rec.Code != http.StatusOK {
		t.Fatalf("unrelated put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if data, err := os.ReadFile(callLog); err == nil && len(bytes.TrimSpace(data)) > 0 {
		t.Fatalf("unrelated save triggered DWS calls:\n%s", data)
	}

	// 对照组：新增订阅携带组织名别名 selector 时必须走 DWS 校验并规范化。
	etag2, body2 := configETagViaGet(t, server)
	var changed dingconfig.Config
	if err := json.Unmarshal(body2, &changed); err != nil {
		t.Fatal(err)
	}
	aliasSource := dingconfig.SourceConfig{Type: "group", Target: "cid-alias", Profile: "Secondary"}
	changed.Subscriptions = append(changed.Subscriptions, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(aliasSource), Platform: "dingtalkdws", Source: aliasSource,
	})
	changedBody, err := json.Marshal(&changed)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag2, changedBody); rec.Code != http.StatusOK {
		t.Fatalf("new alias subscription put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	newIdx := len(engine.Config().Subscriptions) - 1
	if got := engine.Config().Subscriptions[newIdx].Source.Profile; got != "corp-s" {
		t.Fatalf("alias profile selector not canonicalized, got %q", got)
	}
	data, err := os.ReadFile(callLog)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		t.Fatalf("changed profile selector did not trigger DWS validation: %v", err)
	}
}

// 失效 DWS 组织（不在 profile list 中）的订阅保存必须 4xx，
// 磁盘、内存配置全保持旧值。
func TestConfigPutRejectsUnknownProfileSelector(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	writeConfigFakeDWS(t, bin, "", `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"}]}`)

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": bin, "discover_profiles": true}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.ApplyDefaults()

	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)

	etag, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	badSource := dingconfig.SourceConfig{Type: "group", Target: "cid-bad", Profile: "corp-ghost"}
	next.Subscriptions = append(next.Subscriptions, dingconfig.SubscriptionConfig{
		ID: deriveSubscriptionID(badSource), Platform: "dingtalkdws", Source: badSource,
	})
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, etag, nextBody)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("status = %d, want 4xx; body = %s", rec.Code, rec.Body.String())
	}
	if len(engine.Config().Subscriptions) != 0 {
		t.Fatalf("memory config changed despite rejected profile: %+v", engine.Config().Subscriptions)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("disk config written despite rejected profile, stat err = %v", err)
	}
}

// platform options 改成不可执行的 dws_bin：必须 4xx，当前 adapter 保持旧值。
func TestConfigPutRejectsInvalidPlatformOptionsChange(t *testing.T) {
	dir := t.TempDir()
	bin := filepath.Join(dir, "dws")
	writeConfigFakeDWS(t, bin, "", `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"}]}`)

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": bin, "discover_profiles": false}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.ApplyDefaults()

	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)
	oldAdapter := engine.dwsAdapterFor("dingtalkdws")

	etag, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	badPCfg := next.Platforms["dingtalkdws"]
	badPCfg.Options = map[string]any{"dws_bin": filepath.Join(dir, "missing-dws"), "discover_profiles": false}
	next.Platforms["dingtalkdws"] = badPCfg
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	rec := putFullConfig(t, server, etag, nextBody)
	if rec.Code < 400 || rec.Code >= 500 {
		t.Fatalf("status = %d, want 4xx; body = %s", rec.Code, rec.Body.String())
	}
	if got := engine.dwsAdapterFor("dingtalkdws"); got != oldAdapter {
		t.Fatal("adapter replaced despite rejected platform options change")
	}
	if got := engine.Config().Platforms["dingtalkdws"].Options["dws_bin"]; got != bin {
		t.Fatalf("memory platform options changed despite rejection: %v", got)
	}
	if data, err := os.ReadFile(configPath); err == nil && bytes.Contains(data, []byte("missing-dws")) {
		t.Fatalf("disk config contains rejected options:\n%s", data)
	}
}

// 有效新 dws_bin 保存成功后无需重启：adapter 立即切换并命中新 stub。
func TestConfigPutSwitchesAdapterToNewPlatformOptions(t *testing.T) {
	dir := t.TempDir()
	oldBin := filepath.Join(dir, "dws-old")
	writeConfigFakeDWS(t, oldBin, "", `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"}]}`)
	newBin := filepath.Join(dir, "dws-new")
	newLog := filepath.Join(dir, "new-calls.log")
	writeConfigFakeDWS(t, newBin, newLog, `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"}]}`)

	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	platformCfg := cfg.Platforms["dingtalkdws"]
	platformCfg.Options = map[string]any{"dws_bin": oldBin, "discover_profiles": false}
	cfg.Platforms["dingtalkdws"] = platformCfg
	cfg.ApplyDefaults()

	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	server := mustNewServer(t, configPath, cfg, engine)
	oldAdapter := engine.dwsAdapterFor("dingtalkdws")

	etag, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	newPCfg := next.Platforms["dingtalkdws"]
	newPCfg.Options = map[string]any{"dws_bin": newBin, "discover_profiles": false}
	next.Platforms["dingtalkdws"] = newPCfg
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag, nextBody); rec.Code != http.StatusOK {
		t.Fatalf("put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	newAdapter := engine.dwsAdapterFor("dingtalkdws")
	if newAdapter == oldAdapter {
		t.Fatal("adapter not rebuilt after platform options change")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := newAdapter.GetSelf(ctx); err != nil {
		t.Fatalf("new adapter get-self failed: %v", err)
	}
	data, err := os.ReadFile(newLog)
	if err != nil || len(bytes.TrimSpace(data)) == 0 {
		t.Fatalf("new stub was not invoked after adapter switch: %v", err)
	}
}

// platform 删除与默认 dingtalkdws 兜底语义。
func TestPublishPlatformAdaptersRemovalAndDefault(t *testing.T) {
	server, engine, _, _ := newConfigTransactionFixture(t)
	if engine.dwsAdapterFor("dingtalkdws") == nil {
		t.Fatal("default dingtalkdws adapter missing at startup")
	}
	stubDir := t.TempDir()
	stubBin := filepath.Join(stubDir, "dws")
	writeConfigFakeDWS(t, stubBin, "", `{"success":true,"primaryProfile":"corp-p","currentProfile":"corp-p","profiles":[{"corpId":"corp-p","corpName":"Primary","status":"active"}]}`)

	etag, body := configETagViaGet(t, server)
	var withExtra dingconfig.Config
	if err := json.Unmarshal(body, &withExtra); err != nil {
		t.Fatal(err)
	}
	if withExtra.Platforms == nil {
		withExtra.Platforms = map[string]dingconfig.PlatformConfig{}
	}
	withExtra.Platforms["secondary-dws"] = dingconfig.PlatformConfig{
		Type:    "dingtalkdws",
		Options: map[string]any{"dws_bin": stubBin, "discover_profiles": false},
	}
	addBody, err := json.Marshal(&withExtra)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag, addBody); rec.Code != http.StatusOK {
		t.Fatalf("add platform put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if engine.dwsAdapterFor("secondary-dws") == nil {
		t.Fatal("adapter for added platform missing after commit")
	}

	etag2, body2 := configETagViaGet(t, server)
	var removed dingconfig.Config
	if err := json.Unmarshal(body2, &removed); err != nil {
		t.Fatal(err)
	}
	delete(removed.Platforms, "secondary-dws")
	removeBody, err := json.Marshal(&removed)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag2, removeBody); rec.Code != http.StatusOK {
		t.Fatalf("remove platform put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if engine.dwsAdapterFor("secondary-dws") != nil {
		t.Fatal("adapter for removed platform still present")
	}
	if engine.dwsAdapterFor("dingtalkdws") == nil {
		t.Fatal("default dingtalkdws adapter must survive platform removal")
	}
}

// 配置保存不得调用全局 ResetRuntimes：活跃 runtime 必须原样存活。
func TestConfigPutDoesNotResetActiveRuntimes(t *testing.T) {
	server, engine, _, _ := newConfigTransactionFixture(t)
	rt := &agentRuntime{role: "proxy", subID: "sub-live", agentType: "stub"}
	engine.mu.Lock()
	engine.runtimes["subscription:sub-live:proxy"] = rt
	engine.mu.Unlock()

	etag, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	next.GlobalReplyRules = "保存不应打断活跃 turn"
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag, nextBody); rec.Code != http.StatusOK {
		t.Fatalf("put status = %d, body = %s", rec.Code, rec.Body.String())
	}
	engine.mu.Lock()
	got, ok := engine.runtimes["subscription:sub-live:proxy"]
	engine.mu.Unlock()
	if !ok || got != rt {
		t.Fatal("config save reset active runtimes; live turn would be interrupted")
	}
}

// 写盘失败：内存、ETag、磁盘全保持旧值，可原样重试成功。
func TestConfigCommitPersistFailureKeepsOldState(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)

	fail := true
	saver := func(path string, c *dingconfig.Config) error {
		if fail {
			return errors.New("injected disk failure")
		}
		return dingconfig.Save(path, c)
	}
	server, err := newServer(configPath, cfg, engine, saver)
	if err != nil {
		t.Fatal(err)
	}

	etagV1, body := configETagViaGet(t, server)
	var next dingconfig.Config
	if err := json.Unmarshal(body, &next); err != nil {
		t.Fatal(err)
	}
	next.GlobalReplyRules = "失败重试场景"
	nextBody, err := json.Marshal(&next)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etagV1, nextBody); rec.Code == http.StatusOK {
		t.Fatal("put should fail while saver is failing")
	}
	if got := engine.Config().GlobalReplyRules; got != "" {
		t.Fatalf("memory config changed despite persist failure: %q", got)
	}
	etagAfterFail, _ := configETagViaGet(t, server)
	if etagAfterFail != etagV1 {
		t.Fatalf("ETag advanced despite persist failure: %q -> %q", etagV1, etagAfterFail)
	}
	if _, err := os.Stat(configPath); !os.IsNotExist(err) {
		t.Fatalf("disk config written despite saver failure, stat err = %v", err)
	}

	fail = false
	if rec := putFullConfig(t, server, etagV1, nextBody); rec.Code != http.StatusOK {
		t.Fatalf("retry with same ETag should succeed, status = %d, body = %s", rec.Code, rec.Body.String())
	}
	if got := engine.Config().GlobalReplyRules; got != "失败重试场景" {
		t.Fatalf("retry did not commit: %q", got)
	}
}

// Server 与 Engine 共享同一配置对象：连续两次成功提交后指针身份不变；
// 第三次提交保存失败时内容回滚到第二次提交，身份仍不变。
func TestServerEngineShareCommittedConfigIdentityAcrossCommits(t *testing.T) {
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	fail := false
	server, err := newServer(configPath, cfg, engine, func(path string, c *dingconfig.Config) error {
		if fail {
			return errors.New("injected disk failure")
		}
		return dingconfig.Save(path, c)
	})
	if err != nil {
		t.Fatal(err)
	}
	original := server.config

	etag, body := configETagViaGet(t, server)
	var first dingconfig.Config
	if err := json.Unmarshal(body, &first); err != nil {
		t.Fatal(err)
	}
	first.GlobalReplyRules = "第一次提交"
	firstBody, err := json.Marshal(&first)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag, firstBody); rec.Code != http.StatusOK {
		t.Fatalf("first put status = %d, body = %s", rec.Code, rec.Body.String())
	}

	etag2, body2 := configETagViaGet(t, server)
	var second dingconfig.Config
	if err := json.Unmarshal(body2, &second); err != nil {
		t.Fatal(err)
	}
	second.GlobalExecutionRules = "第二次提交"
	secondBody, err := json.Marshal(&second)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag2, secondBody); rec.Code != http.StatusOK {
		t.Fatalf("second put status = %d, body = %s", rec.Code, rec.Body.String())
	}

	if server.config != original {
		t.Fatal("server config pointer rebinding broke shared object identity")
	}
	if server.config.GlobalReplyRules != "第一次提交" || server.config.GlobalExecutionRules != "第二次提交" {
		t.Fatalf("shared config missing committed content: %+v", server.config.GlobalReplyRules)
	}
	if got := engine.Config().GlobalExecutionRules; got != "第二次提交" {
		t.Fatalf("engine view diverged from shared config: %q", got)
	}

	// 第三次提交保存失败：内容回滚到第二次提交，指针身份仍不变。
	fail = true
	etag3, body3 := configETagViaGet(t, server)
	var third dingconfig.Config
	if err := json.Unmarshal(body3, &third); err != nil {
		t.Fatal(err)
	}
	third.GlobalReplyRules = "第三次提交（不应生效）"
	thirdBody, err := json.Marshal(&third)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etag3, thirdBody); rec.Code == http.StatusOK {
		t.Fatal("third put should fail while saver is failing")
	}
	if server.config != original {
		t.Fatal("failed commit rebound the shared config pointer")
	}
	if server.config.GlobalReplyRules != "第一次提交" {
		t.Fatalf("failed commit leaked into shared config: %q", server.config.GlobalReplyRules)
	}
	etagAfter, _ := configETagViaGet(t, server)
	if etagAfter != etag3 {
		t.Fatalf("ETag advanced despite failed commit: %q -> %q", etag3, etagAfter)
	}
}

// 过期整份 PUT 不得静默覆盖并发窄更新：先成功提交一次整份更新，再让
// 持旧 ETag 的整份 PUT 与一次窄 RMW 更新并发竞争。旧 ETag PUT 必须被
// OCC 拒绝（409），窄更新必须保留。
func TestConcurrentNarrowAndFullCommitsNoLostUpdates(t *testing.T) {
	server, engine, _, _ := newConfigTransactionFixture(t)
	etagV1, body := configETagViaGet(t, server)

	var full dingconfig.Config
	if err := json.Unmarshal(body, &full); err != nil {
		t.Fatal(err)
	}
	full.GlobalExecutionRules = "整份提交内容"
	fullBody, err := json.Marshal(&full)
	if err != nil {
		t.Fatal(err)
	}
	if rec := putFullConfig(t, server, etagV1, fullBody); rec.Code != http.StatusOK {
		t.Fatalf("baseline full put status = %d, body = %s", rec.Code, rec.Body.String())
	}

	staleBody := fullBody // 与已提交内容相同，但 ETag 已过期
	var wg sync.WaitGroup
	var staleStatus int
	var staleMu sync.Mutex
	wg.Add(2)
	go func() {
		defer wg.Done()
		_, _ = server.withNarrowConfigCommit(func(cfg *dingconfig.Config) error {
			cfg.GlobalReplyRules = "窄更新内容"
			return nil
		})
	}()
	go func() {
		defer wg.Done()
		rec := putFullConfig(t, server, etagV1, staleBody)
		staleMu.Lock()
		staleStatus = rec.Code
		staleMu.Unlock()
	}()
	wg.Wait()

	staleMu.Lock()
	gotStatus := staleStatus
	staleMu.Unlock()
	if gotStatus != http.StatusConflict {
		t.Fatalf("stale full PUT status = %d, want 409", gotStatus)
	}
	committed := engine.Config()
	if committed.GlobalExecutionRules != "整份提交内容" {
		t.Fatalf("baseline full commit lost: %q", committed.GlobalExecutionRules)
	}
	if committed.GlobalReplyRules != "窄更新内容" {
		t.Fatalf("narrow update lost to concurrent stale full PUT: %q", committed.GlobalReplyRules)
	}
}

// ---- partial body fail-closed 守卫（task-e3f18882）----
//
// PUT /api/config 是整份提交语义，但历史上「部分字段 body」不会被拒绝：
// 缺席的顶层键 decode 后是零值，ApplyDefaults 又把零值补成默认值，于是
// 订阅、agents、全局规则与 platform options 被当成「清空意图」静默复位，
// HTTP 却仍是 200。以下用例全部用 GET 视图做深比对，只依赖对外可见行为：
// 「缺键必须 fail closed」「显式空值仍是合法清空」。

// newConfigGuardFixture 构造带非默认内容的整份配置：订阅、agents、全局
// 规则、platform options 都非默认——静默清空只有这些字段非空时才可观测。
func newConfigGuardFixture(t *testing.T) (*Server, *Engine, string) {
	t.Helper()
	dir := t.TempDir()
	cfg := dingconfig.DefaultConfig()
	cfg.Runtime.DataDir = dir
	cfg.GlobalExecutionRules = "全局执行规则（非默认）\n"
	cfg.GlobalReplyRules = "全局回复规则（非默认）\n"
	cfg.Agents["third_agent"] = dingconfig.AgentConfig{Type: "qoder", WorkDir: "."}
	cfg.Platforms["dingtalkdws"] = dingconfig.PlatformConfig{
		Type: "dingtalkdws",
		Options: map[string]any{
			"dws_bin":           missingDWSBin(dir),
			"discover_profiles": false,
		},
	}
	cfg.Subscriptions = []dingconfig.SubscriptionConfig{
		{
			ID: "sub_guard_user", Name: "护栏单聊", Platform: "dingtalkdws",
			Source: dingconfig.SourceConfig{Type: "user", Target: "user-guard"},
		},
		{
			ID: "sub_guard_group", Name: "护栏群聊", Platform: "dingtalkdws",
			Source: dingconfig.SourceConfig{Type: "group", Target: "conv-guard"},
		},
	}
	// 已提交/已加载的配置都是规范化后的形态：基线先 ApplyDefaults，
	// 整份 round trip 的差异才不会来自无关的默认值补齐。
	cfg.ApplyDefaults()
	configPath := filepath.Join(dir, "config.yaml")
	store, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	engine := NewEngine(cfg, store)
	return mustNewServer(t, configPath, cfg, engine), engine, configPath
}

// configJSONViaGet 取 GET /api/config 的解码视图与强 ETag。深比对以它为准：
// 判定只看对外可见的配置视图，不看内部结构。
func configJSONViaGet(t *testing.T, server *Server) (map[string]any, string) {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "/api/config", nil)
	rec := httptest.NewRecorder()
	server.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /api/config status = %d, body = %s", rec.Code, rec.Body.String())
	}
	var decoded map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &decoded); err != nil {
		t.Fatalf("decode GET /api/config: %v", err)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("GET /api/config missing ETag header")
	}
	return decoded, etag
}

// jsonDiffLeafPaths 返回两份 JSON 之间所有差异的叶子路径（字典序），
// 供「零变化」「只有目标字段变化」的深比对断言使用。
func jsonDiffLeafPaths(a, b any, prefix string) []string {
	switch av := a.(type) {
	case map[string]any:
		bv, ok := b.(map[string]any)
		if !ok {
			return []string{prefix}
		}
		keys := make([]string, 0, len(av)+len(bv))
		seen := make(map[string]bool, len(av))
		for k := range av {
			keys = append(keys, k)
			seen[k] = true
		}
		for k := range bv {
			if !seen[k] {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		var out []string
		for _, k := range keys {
			child := k
			if prefix != "" {
				child = prefix + "." + k
			}
			out = append(out, jsonDiffLeafPaths(av[k], bv[k], child)...)
		}
		return out
	case []any:
		bv, ok := b.([]any)
		if !ok || len(av) != len(bv) {
			return []string{prefix}
		}
		var out []string
		for i := range av {
			out = append(out, jsonDiffLeafPaths(av[i], bv[i], fmt.Sprintf("%s[%d]", prefix, i))...)
		}
		return out
	default:
		if !reflect.DeepEqual(a, b) {
			return []string{prefix}
		}
		return nil
	}
}

// configFileOnDisk 读 config.yaml 的当前字节；文件不存在时返回 nil。
// 「请求零落盘」用前后字节比较判定，不依赖启动期是否已写过文件
// （引擎启动会迁移订阅 ID 并回写配置）。
func configFileOnDisk(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// configBodyWith 复制一份 GET 视图并应用覆盖，序列化为整份 body。
func configBodyWith(t *testing.T, view map[string]any, overrides map[string]any) []byte {
	t.Helper()
	next := make(map[string]any, len(view))
	for k, v := range view {
		next[k] = v
	}
	for k, v := range overrides {
		next[k] = v
	}
	body, err := json.Marshal(next)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

// ① 部分字段 body + 正确 If-Match 必须 fail closed，且配置零变化：
// 对外视图逐字段深比对相等（订阅数、agents、全局规则、platform options）。
func TestConfigPutPartialBodyRejectedWithoutSideEffects(t *testing.T) {
	server, engine, configPath := newConfigGuardFixture(t)
	before, etag := configJSONViaGet(t, server)
	diskBefore := configFileOnDisk(t, configPath)

	rec := putFullConfig(t, server, etag, []byte(`{"global_execution_rules":"只提交这一个字段\n"}`))

	if rec.Code != http.StatusBadRequest {
		t.Fatalf("partial body PUT status = %d, want 400; body = %s", rec.Code, rec.Body.String())
	}
	if body := rec.Body.String(); !strings.Contains(body, "subscriptions") || !strings.Contains(body, "platforms") {
		t.Fatalf("rejection reason must name the missing top-level keys, got %s", body)
	}
	after, _ := configJSONViaGet(t, server)
	if diff := jsonDiffLeafPaths(before, after, ""); len(diff) != 0 {
		t.Fatalf("rejected partial body changed config at %v", diff)
	}
	if got := engine.Config().GlobalExecutionRules; got != "全局执行规则（非默认）\n" {
		t.Fatalf("in-memory rules changed despite rejection: %q", got)
	}
	if diskAfter := configFileOnDisk(t, configPath); !bytes.Equal(diskBefore, diskAfter) {
		t.Fatalf("rejected partial body must not touch config.yaml on disk")
	}
}

// ①b 整份 body 漏掉任意一个顶层键同样必须拒绝。只丢一个键是最危险的
// 形态：其余字段都在，响应与肉眼都看不出异常。键集合取自 GET 视图本身，
// 新增顶层字段会自动进入覆盖范围。
func TestConfigPutBodyMissingAnyTopLevelKeyRejected(t *testing.T) {
	fixture, _, _ := newConfigGuardFixture(t)
	view, _ := configJSONViaGet(t, fixture)
	keys := make([]string, 0, len(view))
	for k := range view {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if len(keys) < 5 {
		t.Fatalf("GET view exposes only %d top-level keys, fixture too thin: %v", len(keys), keys)
	}

	for _, missing := range keys {
		t.Run(missing, func(t *testing.T) {
			server, _, _ := newConfigGuardFixture(t)
			before, etag := configJSONViaGet(t, server)
			body := make(map[string]any, len(before))
			for k, v := range before {
				body[k] = v
			}
			delete(body, missing)
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}

			rec := putFullConfig(t, server, etag, encoded)

			if rec.Code != http.StatusBadRequest {
				t.Fatalf("body missing %q: status = %d, want 400; body = %s", missing, rec.Code, rec.Body.String())
			}
			after, _ := configJSONViaGet(t, server)
			if diff := jsonDiffLeafPaths(before, after, ""); len(diff) != 0 {
				t.Fatalf("body missing %q changed config at %v", missing, diff)
			}
		})
	}
}

// ② GET 视图原样回传必须 200 且零变化：这是「整份 body」的基线形态，
// 也是仓库内所有客户端（Web 控制台、CLI、TUI）实际使用的写法。
func TestConfigPutVerbatimGetViewIsNoop(t *testing.T) {
	server, _, _ := newConfigGuardFixture(t)
	before, etag := configJSONViaGet(t, server)

	rec := putFullConfig(t, server, etag, configBodyWith(t, before, nil))

	if rec.Code != http.StatusOK {
		t.Fatalf("verbatim round trip status = %d, body = %s", rec.Code, rec.Body.String())
	}
	after, _ := configJSONViaGet(t, server)
	if diff := jsonDiffLeafPaths(before, after, ""); len(diff) != 0 {
		t.Fatalf("verbatim round trip changed config at %v", diff)
	}
}

// ②b 整份 body 只改一个目标字段：200 且变化路径集合恰好只有该字段。
func TestConfigPutFullBodyChangesOnlyTargetField(t *testing.T) {
	server, _, _ := newConfigGuardFixture(t)
	before, etag := configJSONViaGet(t, server)

	rec := putFullConfig(t, server, etag, configBodyWith(t, before, map[string]any{
		"global_reply_rules": "新的全局回复规则\n",
	}))

	if rec.Code != http.StatusOK {
		t.Fatalf("full body PUT status = %d, body = %s", rec.Code, rec.Body.String())
	}
	after, _ := configJSONViaGet(t, server)
	if diff := jsonDiffLeafPaths(before, after, ""); !slices.Equal(diff, []string{"global_reply_rules"}) {
		t.Fatalf("full body PUT changed more than the target field: %v", diff)
	}
}

// ③ 显式空值是合法的「清空」意图，必须仍然被接受：`"subscriptions": []`
// 与清空全局规则都不能被缺键校验一刀切禁掉。
func TestConfigPutExplicitEmptyValuesStillAccepted(t *testing.T) {
	t.Run("subscriptions", func(t *testing.T) {
		server, engine, _ := newConfigGuardFixture(t)
		before, etag := configJSONViaGet(t, server)
		if subs, _ := before["subscriptions"].([]any); len(subs) != 2 {
			t.Fatalf("fixture should start with 2 subscriptions, got %v", before["subscriptions"])
		}

		rec := putFullConfig(t, server, etag, configBodyWith(t, before, map[string]any{
			"subscriptions": []any{},
		}))

		if rec.Code != http.StatusOK {
			t.Fatalf("explicit empty subscriptions status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if got := len(engine.Config().Subscriptions); got != 0 {
			t.Fatalf("explicit empty subscriptions not applied, got %d", got)
		}
		after, _ := configJSONViaGet(t, server)
		if diff := jsonDiffLeafPaths(before, after, ""); !slices.Equal(diff, []string{"subscriptions"}) {
			t.Fatalf("explicit empty subscriptions changed more than subscriptions: %v", diff)
		}
	})

	t.Run("global_reply_rules", func(t *testing.T) {
		server, engine, _ := newConfigGuardFixture(t)
		before, etag := configJSONViaGet(t, server)

		rec := putFullConfig(t, server, etag, configBodyWith(t, before, map[string]any{
			"global_reply_rules": "",
		}))

		if rec.Code != http.StatusOK {
			t.Fatalf("explicit empty rules status = %d, want 200; body = %s", rec.Code, rec.Body.String())
		}
		if got := engine.Config().GlobalReplyRules; got != "" {
			t.Fatalf("explicit empty rules not applied, got %q", got)
		}
		after, _ := configJSONViaGet(t, server)
		if diff := jsonDiffLeafPaths(before, after, ""); !slices.Equal(diff, []string{"global_reply_rules"}) {
			t.Fatalf("explicit empty rules changed more than global_reply_rules: %v", diff)
		}
	})
}

// ④ 部分字段 body 且缺 If-Match：仍是 428。缺版本先于 body 形状判定，
// 与既有 fail-closed 语义一致，且无任何副作用。
func TestConfigPutPartialBodyWithoutIfMatchStillReturns428(t *testing.T) {
	server, _, configPath := newConfigGuardFixture(t)
	before, _ := configJSONViaGet(t, server)
	diskBefore := configFileOnDisk(t, configPath)

	rec := putFullConfig(t, server, "", []byte(`{"global_execution_rules":"只提交这一个字段\n"}`))

	if rec.Code != http.StatusPreconditionRequired {
		t.Fatalf("partial body without If-Match status = %d, want 428; body = %s", rec.Code, rec.Body.String())
	}
	after, _ := configJSONViaGet(t, server)
	if diff := jsonDiffLeafPaths(before, after, ""); len(diff) != 0 {
		t.Fatalf("428 response left config changes at %v", diff)
	}
	if diskAfter := configFileOnDisk(t, configPath); !bytes.Equal(diskBefore, diskAfter) {
		t.Fatalf("428 must not touch config.yaml on disk")
	}
}
