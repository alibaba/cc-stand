package pluginruntime

import "strings"

// 参数来自 JSON 或 YAML，数字可能是 int、int64 或 float64。

// String 取一个字符串参数，去掉首尾空白；没有或类型不对时返回空串。
func String(params map[string]any, key string) string {
	s, _ := params[key].(string)
	return strings.TrimSpace(s)
}

// Bool 取一个布尔参数，没有或类型不对时返回 fallback。
func Bool(params map[string]any, key string, fallback bool) bool {
	if v, ok := params[key].(bool); ok {
		return v
	}
	return fallback
}

// Int 取一个整数参数，没有或类型不对时返回 fallback。
func Int(params map[string]any, key string, fallback int) int {
	switch v := params[key].(type) {
	case int:
		return v
	case int64:
		return int(v)
	case float64:
		return int(v)
	}
	return fallback
}

// Strings 取一个字符串列表参数；写成一个字符串时按逗号或顿号拆开。
func Strings(params map[string]any, key string) []string {
	var out []string
	switch raw := params[key].(type) {
	case []string:
		out = raw
	case []any:
		for _, item := range raw {
			if s, ok := item.(string); ok && strings.TrimSpace(s) != "" {
				out = append(out, strings.TrimSpace(s))
			}
		}
	case string:
		for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == '，' || r == '、' }) {
			if s := strings.TrimSpace(part); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
