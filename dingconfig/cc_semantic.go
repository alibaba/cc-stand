package dingconfig

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf8"

	"gopkg.in/yaml.v3"
)

// SemanticTrigger 只在发送人和结构化条件均通过后参与匹配。
type SemanticTrigger struct {
	Description string `yaml:"description" json:"description"`
}

func (d *SemanticTrigger) UnmarshalJSON(data []byte) error {
	type plain SemanticTrigger
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	return dec.Decode((*plain)(d))
}

func (w *CCWhen) UnmarshalJSON(data []byte) error {
	type plain CCWhen
	var p plain
	if err := json.Unmarshal(data, &p); err != nil {
		return err
	}
	if p.Semantic == nil && jsonHasKey(data, "semantic_trigger") {
		return fmt.Errorf("触发描述不能为空")
	}
	*w = CCWhen(p)
	return nil
}

func (w CCWhen) ValidateSemantic() error {
	if w.Semantic == nil {
		return nil
	}
	text := strings.TrimSpace(w.Semantic.Description)
	if text == "" || utf8.RuneCountInString(text) > 500 {
		return fmt.Errorf("触发描述须为 1 至 500 个字符")
	}
	if w.TriggerKeywords != nil && len(w.TriggerKeywords) == 0 {
		return fmt.Errorf("仅启用语义匹配时请省略关键词")
	}
	for _, k := range w.TriggerKeywords {
		if strings.TrimSpace(k) == "" {
			return fmt.Errorf("关键词不能为空")
		}
	}
	return nil
}

// 旧版忽略 semantic_trigger。仅启用语义匹配的规则落盘时对旧版禁用，
// 新版凭显式版本标记还原发送人范围。
type PlainWhenFields CCWhen
type diskWhen struct {
	PlainWhenFields `yaml:",inline"`
	SemanticScope   *string `yaml:"semantic_scope_v1,omitempty" json:"semantic_scope_v1,omitempty"`
}

func (w CCWhen) MarshalYAML() (any, error) {
	d := diskWhen{PlainWhenFields: PlainWhenFields(w)}
	if w.Semantic != nil && len(w.TriggerKeywords) == 0 {
		d.SemanticScope = &w.TriggerScope
		d.TriggerScope = TriggerScopeNone
	}
	return d, nil
}

func (w *CCWhen) UnmarshalYAML(n *yaml.Node) error {
	var stored diskWhen
	if err := n.Decode(&stored); err != nil {
		return err
	}
	p := stored.PlainWhenFields
	if p.Semantic == nil && yamlHasKey(n, "semantic_trigger") {
		return fmt.Errorf("触发描述不能为空")
	}
	if stored.SemanticScope != nil {
		if p.TriggerScope != TriggerScopeNone || p.Semantic == nil || len(p.TriggerKeywords) > 0 {
			return fmt.Errorf("语义匹配的存储标记无效")
		}
		p.TriggerScope = *stored.SemanticScope
	}
	*w = CCWhen(p)
	return w.ValidateSemantic()
}
