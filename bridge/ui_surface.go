package bridge

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
)

// UISurface 是一张界面的当前快照。Messages 的首条是压实后的 createSurface，
// 其后只有仍待交付的函数消息。恢复界面时不需要重放历史点击和增量操作。
type UISurface struct {
	mcpChanged     bool              // 仅用于本次更新事务，持久化前复核邀请。
	InstanceID     string            `json:"instance_id"`
	SurfaceID      string            `json:"surface_id"`
	StandID        string            `json:"stand_id"`
	SubscriptionID string            `json:"subscription_id"`
	CCID           string            `json:"cc_id"`
	ChatSession    string            `json:"chat_session"`
	ItemID         string            `json:"item_id"`
	Version        int               `json:"version"`
	Summary        string            `json:"summary"`
	Messages       []json.RawMessage `json:"messages"`
	PendingCalls   []string          `json:"pending_agent_calls,omitempty"`
	SubmitActions  []string          `json:"submit_actions,omitempty"`
	Submission     *UISubmission     `json:"submission,omitempty"`
}

// UISubmission 只随本人的视图返回。保留提交时的题目和答案，不重放函数消息。
type UISubmission struct {
	Version           int               `json:"version"`
	Summary           string            `json:"summary"`
	Action            string            `json:"action"`
	SourceComponentID string            `json:"source_component_id,omitempty"`
	SubmittedAt       time.Time         `json:"submitted_at"`
	Messages          []json.RawMessage `json:"messages"`
}

type UIEmitRequest struct {
	StandID        string          `json:"stand_id,omitempty"`
	SubscriptionID string          `json:"subscription_id,omitempty"`
	InstanceID     string          `json:"instance_id,omitempty"`
	OperationID    string          `json:"operation_id,omitempty"`
	Version        int             `json:"version,omitempty"`
	Summary        string          `json:"summary,omitempty"`
	SubmitActions  []string        `json:"submit_actions,omitempty"`
	Message        json.RawMessage `json:"message"`
}

type UIActionRequest struct {
	InstanceID  string          `json:"instance_id"`
	OperationID string          `json:"operation_id"`
	Version     int             `json:"version"`
	Message     json.RawMessage `json:"message"`
	DataModel   json.RawMessage `json:"data_model,omitempty"`
}

type uiObject = map[string]any

func uiString(m uiObject, k string) string {
	v, _ := m[k].(string)
	return v
}

// 同时兼容标准封装中的可选 metadata。每个消息只能有一种操作。
func parseUIMessage(raw json.RawMessage, incoming bool) (string, uiObject, error) {
	var msg uiObject
	if json.Unmarshal(raw, &msg) != nil || msg["version"] != "1.0" {
		return "", nil, uiInvalid("请使用 A2UI 1.0 消息")
	}
	var kind string
	var body uiObject
	for name, v := range msg {
		switch name {
		case "version", "metadata":
			continue
		case "createSurface", "updateComponents", "updateDataModel", "deleteSurface", "callRendererFunction", "agentFunctionResponse":
			if incoming {
				return "", nil, uiInvalid("客户端不能发送 " + name)
			}
		case "action", "callAgentFunction", "rendererFunctionResponse", "error":
			if !incoming {
				return "", nil, uiInvalid("服务端不能发送 " + name)
			}
		default:
			return "", nil, uiInvalid("未知 A2UI 消息 " + name)
		}
		if kind != "" {
			return "", nil, uiInvalid("每条消息只能包含一种操作")
		}
		kind = name
		body, _ = v.(uiObject)
	}
	if body == nil {
		return "", nil, uiInvalid("缺少 A2UI 消息内容")
	}
	if strings.Contains(kind, "Function") && uiString(body, "functionCallId") == "" {
		return "", nil, uiInvalid("缺少 functionCallId")
	}
	return kind, body, nil
}

func uiInvalid(message string) error { return httpError{status: 400, msg: message} }

func uiConflict() error { return httpError{status: 409, msg: "界面已更新，请刷新后重试"} }

func uiGone() error { return httpError{status: 410, msg: "界面已关闭或所属对话已变化"} }

func (u *UISurface) createBody() (uiObject, error) {
	if len(u.Messages) == 0 {
		return nil, uiGone()
	}
	_, create, err := parseUIMessage(u.Messages[0], false)
	return create, err
}

func (u *UISurface) setBody(create uiObject) error {
	raw, err := json.Marshal(uiObject{"version": "1.0", "createSurface": create})
	if err != nil {
		return err
	}
	if len(u.Messages) == 0 {
		u.Messages = []json.RawMessage{raw}
	} else {
		u.Messages[0] = raw
	}
	return nil
}

func mergeUIComponents(create uiObject, changes any) error {
	components, _ := create["components"].([]any)
	updates, ok := changes.([]any)
	if !ok {
		return uiInvalid("components 必须是数组")
	}
	index := make(map[string]int, len(components))
	for i, value := range components {
		c, _ := value.(uiObject)
		index[uiString(c, "id")] = i
	}
	for _, value := range updates {
		c, _ := value.(uiObject)
		id := uiString(c, "id")
		if id == "" || uiString(c, "component") == "" {
			return uiInvalid("组件需要 id 和 component")
		}
		if i, ok := index[id]; ok {
			components[i] = value
		} else {
			index[id] = len(components)
			components = append(components, value)
		}
	}
	create["components"] = components
	return validateUIMCP(create, nil)
}

// path 为 JSON Pointer。这里保存模型的值，不解析 @path、@call 等视图表达式。
func updateUIValue(current any, parts []string, value any) (any, error) {
	if len(parts) == 0 {
		return value, nil
	}
	key := strings.NewReplacer("~1", "/", "~0", "~").Replace(parts[0])
	switch data := current.(type) {
	case nil:
		return updateUIValue(uiObject{}, parts, value)
	case uiObject:
		if len(parts) == 1 && value == nil {
			delete(data, key)
			return data, nil
		}
		next, err := updateUIValue(data[key], parts[1:], value)
		data[key] = next
		return data, err
	case []any:
		i, err := strconv.Atoi(key)
		if err != nil || i < 0 || i > len(data) {
			return nil, uiInvalid("数组下标不合法")
		}
		if i == len(data) {
			data = append(data, nil)
		}
		if len(parts) == 1 && value == nil {
			return append(data[:i], data[i+1:]...), nil
		}
		data[i], err = updateUIValue(data[i], parts[1:], value)
		return data, err
	default:
		return nil, uiInvalid("数据路径经过了非容器值")
	}
}

func (u *UISurface) apply(kind string, body uiObject, raw json.RawMessage) error {
	switch kind {
	case "createSurface":
		if uiString(body, "catalogId") == "" {
			return uiInvalid("缺少 catalogId")
		}
		if changes, ok := body["components"]; ok {
			delete(body, "components")
			if err := mergeUIComponents(body, changes); err != nil {
				return err
			}
		}
		if len(u.SubmitActions) > 0 {
			if body["sendDataModel"] != true {
				return uiInvalid("表单需要在 createSurface 中设置 sendDataModel 为 true")
			}
			for i, name := range u.SubmitActions {
				if strings.TrimSpace(name) == "" || slices.Contains(u.SubmitActions[:i], name) || !hasUIAction(body, "", name) {
					return uiInvalid("submit_actions 需要填写已声明的动作名，且不能重复")
				}
			}
		}
		return u.setBody(body)
	case "deleteSurface":
		u.Messages = nil
		return nil
	case "callRendererFunction":
		call, _ := body["callFunction"].(uiObject)
		if uiString(call, "@call") != "viewportWidth" {
			return uiInvalid("UNKNOWN_FUNCTION")
		}
		for _, m := range u.Messages[1:] {
			k, pending, _ := parseUIMessage(m, false)
			if k == kind && pending["functionCallId"] == body["functionCallId"] {
				return uiConflict()
			}
		}
		u.Messages = append(u.Messages, raw)
		return nil
	case "agentFunctionResponse":
		for i, id := range u.PendingCalls {
			if id == body["functionCallId"] {
				u.PendingCalls = append(u.PendingCalls[:i], u.PendingCalls[i+1:]...)
				u.Messages = append(u.Messages, raw)
				return nil
			}
		}
		return uiConflict()
	}
	create, err := u.createBody()
	if err != nil {
		return err
	}
	switch kind {
	case "updateComponents":
		apps := uiMCPApps(create)
		if err := mergeUIComponents(create, body["components"]); err != nil {
			return err
		}
		u.mcpChanged = !reflect.DeepEqual(apps, uiMCPApps(create))
	case "updateDataModel":
		path := uiString(body, "path")
		var parts []string
		if path != "" && path != "/" {
			if !strings.HasPrefix(path, "/") {
				return uiInvalid("数据路径必须以 / 开头")
			}
			parts = strings.Split(path[1:], "/")
		}
		value, ok := body["value"]
		if !ok {
			return uiInvalid("缺少 value")
		}
		create["dataModel"], err = updateUIValue(create["dataModel"], parts, value)
		if err != nil {
			return err
		}
	default:
		return fmt.Errorf("unhandled A2UI message %q", kind)
	}
	return u.setBody(create)
}

// 动作名必须出现在触发组件声明的 event 中。context 是用户输入，不能用于授权。
func declaresUIEvent(v any, name string) bool {
	switch value := v.(type) {
	case []any:
		for _, step := range value {
			if declaresUIEvent(step, name) {
				return true
			}
		}
	case uiObject:
		if ev, ok := value["event"].(uiObject); ok && ev["name"] == name {
			return true
		}
		for _, step := range value {
			if declaresUIEvent(step, name) {
				return true
			}
		}
	}
	return false
}

func hasUIAction(create uiObject, source, name string) bool {
	components, _ := create["components"].([]any)
	for _, entry := range components {
		c, _ := entry.(uiObject)
		if (source == "" || c["id"] == source) && declaresUIEvent(c["action"], name) {
			return true
		}
	}
	return false
}

func validateUIAction(action, create uiObject) error {
	name := uiString(action, "name")
	source := uiString(action, "sourceComponentId")
	if source != "" && name != "" && hasUIAction(create, source, name) {
		return nil
	}
	return uiInvalid("此界面未声明该操作")
}
