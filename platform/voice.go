package platform

import "strings"

// VoiceText only takes recognized text fields, never arbitrary nested
// metadata (which can include credential-bearing media URLs).
func VoiceText(values map[string]any) string {
	for _, key := range []string{"transText", "recognition", "transcription", "trans_text"} {
		v := values[key]
		if obj, ok := v.(map[string]any); ok {
			v = obj["text"]
		}
		if s, ok := v.(string); ok && len(s) <= 32<<10 && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
	}
	return ""
}
