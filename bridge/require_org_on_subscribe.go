package bridge

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

// 新建单聊订阅必须有显式组织（require-org-on-subscribe，v2.5.3+）。
// 设计见 docs/require-org-on-subscribe-design.md。
//
// 背景：空 profile 单聊订阅经 D1 探测，双组织歧义时永久留下警示三角
// （blank_profile_unresolved）。三个产生路径——订阅创建、整份配置保存
// 新增、订阅 fork——都允许空 profile 落库。本文件只封死「新增」：
//   - 新建单聊（type=user）订阅空 profile 时，物化为当前主组织的稳定
//     selector（显式落库，不再留空）；主组织无法确认时 400 报可操作文案。
//   - 存量空 profile 订阅一律不动（D1 存量治理范畴）。
//   - 群订阅行为本期不改。

// requireOrgProbeTimeout 约束新建订阅物化主组织时的 DWS profile 发现，
// 避免 DWS 卡住时创建请求无上限挂起。
const requireOrgProbeTimeout = 10 * time.Second

// requireOrgOnNewDirectSource 对新建订阅的 source 执行「单聊必须显式组织」
// 门禁：非单聊或已有显式 profile 直接放行；空 profile 物化为当前主组织的
// 稳定 selector。只允许在新增路径（创建、配置保存新增、fork）调用；
// 存量订阅不走这里。
func (s *Server) requireOrgOnNewDirectSource(ctx context.Context, source *dingconfig.SourceConfig, platform ...string) error {
	if source == nil || strings.TrimSpace(source.Type) != "user" {
		return nil
	}
	if strings.TrimSpace(source.Profile) != "" {
		return nil
	}
	instance := "dingtalkdws"
	if len(platform) > 0 {
		instance = firstNonEmpty(platform[0], instance)
	}
	resolver := capabilityFor[platformapi.SourceResolver](s.engine, instance)
	if resolver == nil {
		return nil
	}
	probeCtx, cancel := context.WithTimeout(ctx, requireOrgProbeTimeout)
	defer cancel()
	resolved, err := resolver.ResolveSource(probeCtx, *source)
	if err != nil {
		return httpError{
			status: http.StatusBadRequest,
			msg:    "新建单聊订阅必须显式指定组织：无法确认当前主组织（" + err.Error() + "）。请从候选列表选择带组织标签的会话，或在 source.profile 填写目标组织的 profile 后重试",
		}
	}
	*source = resolved
	return nil
}

// primaryProfileSelector 返回当前主组织的稳定 selector（profile list 顺序
// 首位，与 explicitProfileSelector 的 selectors[0] 约定一致）。发现被禁用、
// 调用失败或结果为空时返回错误。
func (s *Server) primaryProfileSelector(ctx context.Context) (string, error) {
	pcfg := s.configSnapshot().Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)
	probeCtx, cancel := context.WithTimeout(ctx, requireOrgProbeTimeout)
	defer cancel()
	selectors, err := adapter.ActiveProfileSelectors(probeCtx)
	if err != nil {
		return "", err
	}
	if len(selectors) == 0 {
		return "", errors.New("DWS 当前没有活跃组织")
	}
	return selectors[0], nil
}

// handleDWSActiveProfiles 暴露当前活跃组织清单（含组织名与主/当前标记），
// 供添加订阅对话框给每个候选显式标注组织——物化是落库行为，展示不能省。
func (s *Server) handleDWSActiveProfiles(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodGet {
		return nil, methodNotAllowed()
	}
	pcfg := s.configSnapshot().Platforms["dingtalkdws"]
	adapter := dingtalkdws.New(pcfg.Options)
	ctx, cancel := context.WithTimeout(r.Context(), requireOrgProbeTimeout)
	defer cancel()
	return adapter.ActiveProfiles(ctx)
}
