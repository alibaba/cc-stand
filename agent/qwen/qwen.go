package qwen

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/oneshotcli"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

var descriptor = oneshotcli.Descriptor{
	ID:                           "qwen",
	DisplayName:                  "Qwen Code",
	DefaultBinary:                "qwen",
	BinOptionKeys:                []string{"qwen_bin"},
	InstallHint:                  "install Qwen Code CLI (`npm install -g @qwen-code/qwen-code`) or set agents.<name>.options.qwen_bin",
	ProjectSkillsDir:             ".qwen/skills",
	UserSkillsDir:                ".qwen/skills",
	ProjectMemoryRel:             "QWEN.md",
	GlobalMemoryRel:              ".qwen/QWEN.md",
	SystemPromptPrependFirstTurn: true,
	Models: []agentruntime.ModelOption{
		{Name: "qwen3-coder-plus", Desc: "Qwen3 Coder Plus"},
		{Name: "qwen-max-latest", Desc: "Qwen Max Latest"},
	},
	PrepareTurn: prepareQwenTurn,
}

// New constructs a Qwen Code CLI agent instance.
func New(opts map[string]any) (agentruntime.Agent, error) {
	return oneshotcli.NewBaseAgent(descriptor, opts)
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return oneshotcli.Definition(descriptor)
}

type qwenEvent struct {
	Type      string          `json:"type"`
	Subtype   string          `json:"subtype,omitempty"`
	SessionID string          `json:"session_id,omitempty"`
	Result    string          `json:"result,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
	Message   json.RawMessage `json:"message,omitempty"`
	Error     json.RawMessage `json:"error,omitempty"`
	Usage     *struct {
		InputTokens          int64 `json:"input_tokens"`
		OutputTokens         int64 `json:"output_tokens"`
		CacheReadInputTokens int64 `json:"cache_read_input_tokens"`
	} `json:"usage,omitempty"`
}

type qwenMessage struct {
	Content []struct {
		Type      string          `json:"type"`
		Thinking  string          `json:"thinking,omitempty"`
		Text      string          `json:"text,omitempty"`
		ID        string          `json:"id,omitempty"`
		Name      string          `json:"name,omitempty"`
		Input     json.RawMessage `json:"input,omitempty"`
		ToolUseID string          `json:"tool_use_id,omitempty"`
		Content   json.RawMessage `json:"content,omitempty"`
	} `json:"content"`
}

func prepareQwenTurn(_ context.Context, _ string, in oneshotcli.TurnInput) (*oneshotcli.TurnPlan, error) {
	args := []string{"--output-format", "stream-json"}
	if m := strings.TrimSpace(in.Model); m != "" && m != "auto" {
		args = append(args, "--model", m)
	}
	if in.IsResume && in.SessionID != "" {
		args = append(args, "--resume", in.SessionID)
	}
	if in.Mode == "yolo" {
		args = append(args, "--yolo")
	}

	prompt := in.Prompt
	var (
		sessionID     = in.SessionID
		lastAssistant string
		finalResult   string
		errText       string
		inputTokens   int64
		outputTokens  int64
		cacheRead     int64
	)

	return &oneshotcli.TurnPlan{
		Args:      args,
		StdinText: &prompt,
		OnLine: func(line string, emit func(agentruntime.Event)) bool {
			line = strings.TrimSpace(line)
			if line == "" {
				return false
			}
			var evt qwenEvent
			if json.Unmarshal([]byte(line), &evt) != nil {
				return false
			}
			if evt.SessionID != "" {
				sessionID = evt.SessionID
			}
			switch evt.Type {
			case "assistant":
				var msg qwenMessage
				if json.Unmarshal(evt.Message, &msg) == nil {
					var turnText strings.Builder
					for _, block := range msg.Content {
						switch block.Type {
						case "thinking":
							if block.Thinking != "" {
								emit(agentruntime.Event{Type: agentruntime.EventThinking, Content: block.Thinking, SessionID: sessionID})
							}
						case "text":
							if block.Text != "" {
								turnText.WriteString(block.Text)
								emit(agentruntime.Event{Type: agentruntime.EventText, Content: block.Text, SessionID: sessionID})
							}
						case "tool_use":
							emit(agentruntime.Event{
								Type:       agentruntime.EventToolUse,
								ToolName:   block.Name,
								ToolCallID: block.ID,
								ToolInput:  strings.TrimSpace(string(block.Input)),
								SessionID:  sessionID,
							})
						}
					}
					if turnText.Len() > 0 {
						lastAssistant = turnText.String()
					}
				}
			case "user":
				var msg qwenMessage
				if json.Unmarshal(evt.Message, &msg) == nil {
					for _, block := range msg.Content {
						if block.Type == "tool_result" {
							var text string
							if json.Unmarshal(block.Content, &text) != nil {
								text = strings.TrimSpace(string(block.Content))
							}
							emit(agentruntime.Event{
								Type:       agentruntime.EventToolResult,
								ToolCallID: block.ToolUseID,
								ToolResult: text,
								SessionID:  sessionID,
							})
						}
					}
				}
			case "result":
				if evt.IsError || evt.Subtype == "error" || evt.Subtype == "failed" {
					errText = extractQwenError(evt.Error, evt.Result)
				} else {
					finalResult = evt.Result
				}
				if !in.IsResume && evt.Usage != nil {
					inputTokens = evt.Usage.InputTokens
					outputTokens = evt.Usage.OutputTokens
					cacheRead = evt.Usage.CacheReadInputTokens
				}
			case "error":
				errText = extractQwenError(evt.Error, evt.Result)
			}
			return false
		},
		Finalize: func(exitErr error, cancelled bool, stderr string, _ func(agentruntime.Event)) oneshotcli.TurnOutcome {
			if cancelled {
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: errors.New("qwen turn cancelled")}
			}
			if errText != "" {
				if stderr != "" && !strings.Contains(errText, stderr) {
					errText = errText + ": " + stderr
				}
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: fmt.Errorf("qwen: %s", errText)}
			}
			content := finalResult
			if content == "" {
				content = lastAssistant
			}
			if exitErr != nil && content == "" {
				msg := exitErr.Error()
				if stderr != "" {
					msg = msg + ": " + stderr
				}
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: fmt.Errorf("qwen: %s", msg)}
			}
			return oneshotcli.TurnOutcome{
				SessionID:       sessionID,
				Content:         content,
				InputTokens:     inputTokens,
				OutputTokens:    outputTokens,
				CacheReadTokens: cacheRead,
			}
		},
	}, nil
}

func extractQwenError(raw json.RawMessage, fallback string) string {
	if len(raw) > 0 {
		var s string
		if json.Unmarshal(raw, &s) == nil && strings.TrimSpace(s) != "" {
			return strings.TrimSpace(s)
		}
		var obj struct {
			Message string `json:"message"`
		}
		if json.Unmarshal(raw, &obj) == nil && strings.TrimSpace(obj.Message) != "" {
			return strings.TrimSpace(obj.Message)
		}
	}
	if strings.TrimSpace(fallback) != "" {
		return strings.TrimSpace(fallback)
	}
	return "qwen execution failed"
}
