package bridge

import (
	"net/http"

	"github.com/alibaba/cc-stand/dingconfig"
)

// 配置读回不含密钥，整份 PUT 只对同一配置、同一地址保留原值。
// 改名时旧配置必须一起移除，不能从另一个仍在使用的配置复制 Key。
func (s *Server) prepareRouterProfiles(before, next *dingconfig.Config) error {
	checkStands := false
	for name, a := range next.Agents {
		if a.Type != dingconfig.APIOnly {
			continue
		}
		old, existed := before.Agents[name]
		if old.Type != dingconfig.APIOnly {
			checkStands = true
		}
		if a.APIKey != "" {
			continue
		}
		if !existed {
			for prev, candidate := range before.Agents {
				if _, kept := next.Agents[prev]; kept || candidate.Type != dingconfig.APIOnly || candidate.BaseURL != a.BaseURL || candidate.Model != a.Model {
					continue
				}
				if old.Type != "" {
					return httpError{status: http.StatusBadRequest, msg: "无法确定原配置，请重新输入 API Key"}
				}
				old = candidate
			}
		}
		if old.Type != dingconfig.APIOnly || old.BaseURL != a.BaseURL {
			return httpError{status: http.StatusBadRequest, msg: "首次配置或更改 Base URL 后，请输入 API Key"}
		}
		a.APIKey = old.APIKey
		next.Agents[name] = a
	}
	if checkStands && s.workspace != nil {
		stands, err := s.workspace.Stands()
		if err != nil {
			return treeAPIError(err)
		}
		for _, stand := range stands {
			if next.Agents[stand.ProxyAgent].Type == dingconfig.APIOnly || next.Agents[stand.ExecutionAgent].Type == dingconfig.APIOnly {
				return httpError{status: http.StatusBadRequest, msg: "该配置已用于 Stand 的消息处理或任务执行，不能改为仅 API"}
			}
		}
	}
	return nil
}
