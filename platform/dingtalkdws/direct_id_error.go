package dingtalkdws

import "encoding/json"

// InvalidDirectOpenIDError contains no CLI output or account identifiers.
type InvalidDirectOpenIDError struct{}

func (*InvalidDirectOpenIDError) Error() string {
	return "DWS 单聊 openDingTalkId 不符合当前版本格式"
}

func invalidDirectOpenID(data []byte) bool {
	var body struct {
		Error struct {
			Category         string `json:"category"`
			ExecutionStarted *bool  `json:"execution_started"`
			Details          struct {
				Flag         string `json:"flag"`
				ExpectedType string `json:"expectedType"`
			} `json:"details"`
		} `json:"error"`
	}
	return json.Unmarshal(data, &body) == nil && body.Error.Category == "validation" &&
		body.Error.ExecutionStarted != nil && !*body.Error.ExecutionStarted &&
		body.Error.Details.Flag == "--open-dingtalk-id" && body.Error.Details.ExpectedType == "current_d_openDingTalkId"
}
