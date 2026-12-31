package bridge

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// 只从 root 可达的组件重建来客题面。只读绑定在预览时展开为文字或数值，
// 仍须确认其路径，但不进入可回传的 dataModel。
func publicUI(u *UISurface) (*UISurface, []string, error) {
	body, err := u.createBody()
	if err != nil {
		return nil, nil, err
	}
	p := uiProjection{
		source: map[string]uiObject{}, visited: map[string]bool{},
		paths: map[string]bool{}, hidden: map[string]bool{}, model: body["dataModel"], inputs: uiObject{},
	}
	components, _ := body["components"].([]any)
	for _, entry := range components {
		c, _ := entry.(uiObject)
		p.source[uiString(c, "id")] = c
		if hiddenUIComponent(c) {
			p.hidden[uiBindingPath(c["value"])] = true
		}
	}
	if !p.visit("root") {
		return nil, nil, uiInvalid("无法独立显示这张卡片，请检查组件、字段绑定和本机函数")
	}
	if err := validateUIMCP(body, &p); err != nil {
		return nil, nil, err
	}
	create := uiObject{"surfaceId": u.SurfaceID, "catalogId": "cc-stand", "components": p.components,
		"sendDataModel": body["sendDataModel"] == true, "dataModel": p.inputs}
	for _, name := range u.SubmitActions {
		if !hasUIAction(create, "", name) {
			return nil, nil, uiInvalid("来客表单缺少提交动作")
		}
	}
	shown := &UISurface{InstanceID: u.InstanceID, SurfaceID: u.SurfaceID, Version: u.Version, Summary: u.Summary, SubmitActions: u.SubmitActions}
	if err := shown.setBody(create); err != nil {
		return nil, nil, err
	}
	paths := slices.Sorted(maps.Keys(p.paths))
	if paths == nil {
		paths = []string{}
	}
	return shown, paths, nil
}

type uiProjection struct {
	source                 map[string]uiObject
	visited, paths, hidden map[string]bool
	components             []any
	model                  any
	inputs                 uiObject
}

func uiBindingPath(v any) string {
	binding, _ := v.(uiObject)
	if path, ok := binding["@path"].(string); ok {
		return path
	}
	return uiString(binding, "path")
}

func hiddenUIComponent(c uiObject) bool {
	accessibility, _ := c["@accessibility"].(uiObject)
	return c["component"] == "TextField" && c["variant"] == "obscured" || accessibility["hidden"] != nil && accessibility["hidden"] != false
}

func uiFieldValue(model any, path string) (any, bool) {
	var ok bool
	for part := range strings.SplitSeq(path[1:], "/") {
		m, _ := model.(uiObject)
		key := strings.NewReplacer("~1", "/", "~0", "~").Replace(part)
		if model, ok = m[key]; !ok {
			return nil, false
		}
	}
	return model, true
}

func (p *uiProjection) bind(path string) bool {
	if !strings.HasPrefix(path, "/") || path == "/" || p.hidden[path] {
		return false
	}
	p.paths[path] = true
	return true
}

func (p *uiProjection) text(value any) (string, bool) {
	if path := uiBindingPath(value); path != "" {
		if !p.bind(path) {
			return "", false
		}
		value, _ = uiFieldValue(p.model, path)
	}
	text, ok := value.(string)
	return text, ok
}

func (p *uiProjection) visit(id string) bool {
	if done, seen := p.visited[id]; seen {
		return done
	}
	src := p.source[id]
	kind := uiString(src, "component")
	if id == "" || hiddenUIComponent(src) {
		return false
	}
	p.visited[id] = false
	dst := uiObject{"id": id, "component": kind}
	p.components = append(p.components, dst)
	switch kind {
	case "Column", "Row", "List":
		children, _ := src["children"].([]any)
		visible := []any{}
		for _, entry := range children {
			child, _ := entry.(string)
			c := p.source[child]
			if hiddenUIComponent(c) {
				continue
			}
			if !p.visit(child) {
				return false
			}
			visible = append(visible, child)
		}
		if len(visible) == 0 {
			return false
		}
		dst["children"] = visible
	case "Tabs":
		tabs, _ := src["tabs"].([]any)
		if len(tabs) == 0 {
			return false
		}
		visible := make([]any, 0, len(tabs))
		for _, item := range tabs {
			tab, _ := item.(uiObject)
			title, ok := p.text(tab["title"])
			child := uiString(tab, "child")
			if !ok || !p.visit(child) {
				return false
			}
			visible = append(visible, uiObject{"title": title, "child": child})
		}
		dst["tabs"] = visible
	case "Card", "Button":
		child := uiString(src, "child")
		if !p.visit(child) {
			return false
		}
		dst["child"] = child
		if kind == "Button" {
			action, _ := src["action"].(uiObject)
			event, _ := action["event"].(uiObject)
			name := uiString(event, "name")
			if name == "" {
				return false
			}
			dst["action"] = uiObject{"event": uiObject{"name": name}}
		}
	case "McpApp":
		dst["@catalogId"] = uiMCPCatalog
		for _, key := range []string{"htmlContent", "title", "data"} {
			if v, ok := src[key]; ok {
				dst[key] = v
			}
		}
	case "Divider":
	case "Text":
		text, ok := p.text(src["text"])
		if !ok {
			return false
		}
		dst["text"] = text
	case "Progress", "TextField", "DateTimeInput", "ChoicePicker", "CheckBox", "Slider":
		if !p.field(src, dst) {
			return false
		}
	default:
		return false
	}
	p.visited[id] = true
	return true
}

func (p *uiProjection) field(src, dst uiObject) bool {
	for _, key := range []string{"label", "placeholder"} {
		if v, exists := src[key]; exists {
			text, ok := p.text(v)
			if !ok {
				return false
			}
			dst[key] = text
		}
	}
	kind := uiString(src, "component")
	if kind == "ChoicePicker" {
		options, _ := src["options"].([]any)
		if len(options) == 0 {
			return false
		}
		items := make([]any, 0, len(options))
		for _, item := range options {
			option, _ := item.(uiObject)
			label, ok := p.text(option["label"])
			v, isString := option["value"].(string)
			if !ok || !isString {
				return false
			}
			items = append(items, uiObject{"value": v, "label": label})
		}
		dst["options"] = items
	}
	for _, key := range []string{"variant", "min", "max", "steps", "enableDate", "enableTime"} {
		switch v := src[key].(type) {
		case string, float64, bool:
			dst[key] = v
		}
	}
	path := uiBindingPath(src["value"])
	if kind == "Progress" {
		v := src["value"]
		if path != "" {
			if !p.bind(path) {
				return false
			}
			v, _ = uiFieldValue(p.model, path)
		}
		value, ok := v.(float64)
		dst["value"] = value
		return ok
	}
	if !p.bind(path) {
		return false
	}
	dst["value"] = uiObject{"@path": path}
	return projectUIInput(dst, p.model, p.inputs)
}

func projectUIInput(c uiObject, model any, out uiObject) bool {
	path := uiBindingPath(c["value"])
	v, present := uiFieldValue(model, path)
	if !present {
		return true
	}
	switch uiString(c, "component") {
	case "ChoicePicker":
		values, ok := v.([]any)
		if !ok || len(values) > 1 && c["variant"] != "multipleSelection" {
			return false
		}
		options, _ := c["options"].([]any)
		allowed := map[string]bool{}
		for _, entry := range options {
			option, _ := entry.(uiObject)
			allowed[uiString(option, "value")] = true
		}
		for _, entry := range values {
			value, ok := entry.(string)
			if !ok || !allowed[value] {
				return false
			}
			delete(allowed, value)
		}
	case "Slider":
		value, ok := v.(float64)
		min, _ := c["min"].(float64)
		max, _ := c["max"].(float64)
		if !ok || value < min || value > max {
			return false
		}
	case "CheckBox":
		if _, ok := v.(bool); !ok {
			return false
		}
	case "TextField", "DateTimeInput":
		if _, ok := v.(string); !ok {
			return false
		}
	default:
		return false
	}
	_, err := updateUIValue(out, strings.Split(path[1:], "/"), v)
	return err == nil
}

// 使用来客题面本身校验输入。重建结果必须与回传模型完全一致，避免写入未声明的同级字段。
func validatePublicUIInput(u *UISurface, data json.RawMessage) error {
	if len(data) == 0 {
		return nil
	}
	body, err := u.createBody()
	if err != nil {
		return err
	}
	var values uiObject
	if body["sendDataModel"] != true || json.Unmarshal(data, &values) != nil || values == nil {
		return uiInvalid("卡片不接受此数据模型")
	}
	projected := uiObject{}
	components, _ := body["components"].([]any)
	for _, entry := range components {
		c, _ := entry.(uiObject)
		if uiBindingPath(c["value"]) != "" && !projectUIInput(c, values, projected) {
			return uiInvalid("请按题面填写有效的值")
		}
	}
	if !reflect.DeepEqual(projected, values) {
		return uiInvalid("提交包含未开放的字段")
	}
	return nil
}
