package bridge

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	"gopkg.in/yaml.v3"
)

// ErrConfigConflict 表示乐观并发校验失败：客户端提交的 ETag 已过期。
// 调用方应以 409 回应最新配置快照和当前 ETag，让客户端刷新后重放。
var ErrConfigConflict = errors.New("bridge: config etag conflict")

// ErrConfigUnchanged 由 UpdateConfig 的 mutate 返回，表示无需提交：
// 跳过持久化，对外是成功。
var ErrConfigUnchanged = errors.New("bridge: config unchanged")

// configETag 计算配置的强 ETag：对落盘形态（ApplyDefaults 后的 YAML
// 字节）取 sha256。它是纯内容 hash：相同配置内容在任何进程、任何重启
// 之后都得到相同 ETag，不依赖时间戳或进程内计数，也没有 JS number
// 精度问题。序列化失败返回错误，不做兜底猜测。
func configETag(cfg *dingconfig.Config) (string, error) {
	if cfg == nil {
		return "", fmt.Errorf("bridge: compute etag for nil config")
	}
	normalized := cfg.Clone()
	normalized.ApplyDefaults()
	data, err := yaml.Marshal(normalized)
	if err != nil {
		return "", fmt.Errorf("bridge: serialize config for etag: %w", err)
	}
	sum := sha256.Sum256(data)
	return `"` + hex.EncodeToString(sum[:]) + `"`, nil
}

// parseIfMatch 解析 If-Match 头部。返回 (value, present)：
// 头部缺失或空白返回 ("", false)，调用方必须拒绝整份 PUT（428）。
// 头部存在时原样返回修剪后的值；是否构成对当前强 ETag 的精确匹配由
// 提交层判定。`*` 和非法值不构成精确匹配；仅同 hash 的代理弱化值被
// 提交层按配置版本 token 兼容（见 ifMatchSatisfied）。
func parseIfMatch(header string) (string, bool) {
	trimmed := strings.TrimSpace(header)
	if trimmed == "" {
		return "", false
	}
	return trimmed, true
}

// ifMatchSatisfied 接受与当前强 ETag 精确相等的单个值，外加一种限定兼容：
// 压缩中间层（如 Devix ingress 的 nginx）会把强 ETag 弱化成 W/"<同一 hash>"。
// 仅当弱校验器的引号值与当前配置内容 ETag 完全相同（64 位小写 hex）时才
// 视为匹配；这是配置内容版本 token 的应用层兼容，不是通用 HTTP If-Match
// 弱比较语义。`*`、逗号列表、多重 W/、不同/过期 hash 一律拒绝。
func ifMatchSatisfied(headerValue, currentETag string) bool {
	candidate := strings.TrimSpace(headerValue)
	if candidate == "" || candidate == "*" {
		return false
	}
	if strings.HasPrefix(candidate, "W/") {
		unwrapped := strings.TrimPrefix(candidate, "W/")
		if !isConfigContentETag(unwrapped) || unwrapped != currentETag {
			return false
		}
		candidate = unwrapped
	}
	if strings.Contains(candidate, ",") {
		return false
	}
	return candidate == currentETag
}

// isConfigContentETag 只认配置内容 ETag 的形状："<64 位小写 hex>"。
// 用于把「代理弱化」与任意/畸形弱校验器区分开。
func isConfigContentETag(value string) bool {
	if len(value) != 66 || value[0] != '"' || value[65] != '"' {
		return false
	}
	for i := 1; i < 65; i++ {
		c := value[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}

// ConfigSnapshotAndETag 原子返回当前配置 clone 快照与对应的强 ETag，
// 保证 GET /api/config 的正文与 ETag 来自同一份已提交配置。
func (e *Engine) ConfigSnapshotAndETag() (*dingconfig.Config, string, error) {
	e.pollMu.RLock()
	defer e.pollMu.RUnlock()
	etag, err := configETag(e.cfg)
	if err != nil {
		return nil, "", err
	}
	return e.cfg.Clone(), etag, nil
}

// requireFullConfigBody 校验 PUT /api/config 的 body 是整份配置提交：
// 必须显式携带 Config 的全部顶层键，否则返回 400 且配置零变化。
//
// 判定的是「键缺席」而不是「值为空」。缺席的顶层字段 decode 后是零值，
// ApplyDefaults 再把零值补成默认值，于是「我没提这个字段」被当成「清空
// 这个字段」：订阅、agents、全局规则与 platform options 会被静默复位，
// 而响应仍是 200。显式空值（`"subscriptions": []`、`"global_reply_rules": ""`）
// 仍然是合法的清空意图，一律放行。
//
// 非 JSON 对象的 body 不在这里判定，交给后续 decode 保持既有错误语义。
func requireFullConfigBody(body []byte) error {
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return nil
	}
	var missing []string
	for _, key := range dingconfig.ConfigTopLevelJSONKeys() {
		if _, ok := raw[key]; !ok {
			missing = append(missing, key)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return httpError{
		status: http.StatusBadRequest,
		msg: fmt.Sprintf("整份配置更新要求 body 携带全部顶层键，当前缺少 %s。PUT /api/config 不是部分更新接口：请先 GET /api/config，只修改目标字段后整份提交；确实要清空某字段时请显式提交空值（例如 \"subscriptions\": []）",
			strings.Join(missing, "、")),
	}
}

// CommitConfigCAS 是整份配置提交的唯一入口（PUT 语义）：
// 在配置 authority 锁（pollMu 短临界区）内精确校验 ETag、原子持久化、
// 再原子发布内存配置与受影响的 platform adapter。
//
//   - expectETag 必须与当前强 ETag 精确相等；缺失、`*`、弱校验器或任何
//     其他值都 fail closed（缺失由调用方以 428 拒绝，其余按 409 冲突）。
//   - 提交保存的是 next 的 clone，不持有调用方（请求 body）指针。
//   - persist 在写锁内执行，只允许纯校验与配置文件写入，不得发起 DWS
//     等外部调用（外部验证必须在调用前于锁外完成）。persist 为 nil 时
//     使用引擎注入的 saveConfig。
//   - 持久化失败：不切换内存态、不重建 adapter，磁盘保持旧版本。
//   - 发布采用内容换页（*e.cfg = *candidate）：Server 与 Engine 共享的
//     配置指针身份保持不变，双方始终读同一份已提交配置。
//
// 成功后返回提交后的快照与新 ETag；ETag 过期返回 ErrConfigConflict
// 与当前快照/ETag。
func (e *Engine) CommitConfigCAS(next *dingconfig.Config, expectETag string, persist func(*dingconfig.Config) error) (*dingconfig.Config, string, error) {
	if next == nil {
		return nil, "", fmt.Errorf("bridge: commit nil config")
	}
	if strings.TrimSpace(expectETag) == "" {
		return nil, "", fmt.Errorf("bridge: full config commit requires If-Match ETag")
	}
	candidate := next.Clone()
	candidateETag, err := configETag(candidate)
	if err != nil {
		return nil, "", err
	}
	e.pollMu.Lock()
	defer e.pollMu.Unlock()
	currentETag, err := configETag(e.cfg)
	if err != nil {
		return nil, "", err
	}
	if !ifMatchSatisfied(expectETag, currentETag) {
		return e.cfg.Clone(), currentETag, ErrConfigConflict
	}
	if persist == nil {
		persist = e.saveConfig
	}
	candidates, err := buildPlatforms(candidate, e.cfg, e.platforms, e.platformRegistry)
	if err != nil {
		return e.cfg.Clone(), currentETag, err
	}
	if persist != nil {
		if err := persist(candidate); err != nil {
			return e.cfg.Clone(), currentETag, fmt.Errorf("bridge: persist config: %w", err)
		}
	}
	// ETag 已在 persist 前对 candidate 算好（与落盘内容同源）：持久化成功
	// 后不存在再失败导致磁盘新/内存旧的窗口。
	*e.cfg = *candidate
	e.store.publishArchiveSources(candidate)
	e.publishPlatforms(candidates)
	e.syncTimerCCs()
	return e.cfg.Clone(), candidateETag, nil
}
