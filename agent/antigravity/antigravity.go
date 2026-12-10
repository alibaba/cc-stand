package antigravity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
	"github.com/alibaba/cc-stand/internal/oneshotcli"
)

func init() {
	agentruntime.DefaultRegistry.MustRegister(Definition())
}

var (
	agyConversationIDRe = regexp.MustCompile(`conversation=([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)
	agyPrintTimeoutRe   = regexp.MustCompile(`Print mode: timed out after \d+ polls`)
	agyProviderErrorRe  = regexp.MustCompile(`agent executor error:\s*(.+)`)

	streamFlagMu    sync.Mutex
	streamFlagCache = map[string]bool{}
)

var descriptor = oneshotcli.Descriptor{
	ID:                           "antigravity",
	DisplayName:                  "Antigravity",
	DefaultBinary:                "agy",
	BinOptionKeys:                []string{"antigravity_bin", "agy_bin"},
	InstallHint:                  "install Antigravity CLI (`agy`) or set agents.<name>.options.agy_bin",
	ProjectSkillsDir:             ".agents/skills",
	UserSkillsDir:                ".gemini/antigravity/skills",
	ProjectMemoryRel:             "AGENTS.md",
	GlobalMemoryRel:              ".gemini/AGENTS.md",
	SystemPromptPrependFirstTurn: true,
	PrepareTurn:                  prepareAntigravityTurn,
}

// New constructs an Antigravity CLI (`agy`) agent instance.
func New(opts map[string]any) (agentruntime.Agent, error) {
	return oneshotcli.NewBaseAgent(descriptor, opts)
}

// Definition describes this compiled adapter without starting a process.
func Definition() agentruntime.Definition {
	return oneshotcli.Definition(descriptor)
}

func supportsStreamJSONOutput(binPath string) bool {
	streamFlagMu.Lock()
	if supported, ok := streamFlagCache[binPath]; ok {
		streamFlagMu.Unlock()
		return supported
	}
	streamFlagMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, binPath, "--help").CombinedOutput()
	supported := strings.Contains(string(out), "--output-format")

	streamFlagMu.Lock()
	streamFlagCache[binPath] = supported
	streamFlagMu.Unlock()
	return supported
}

type agyStreamEvent struct {
	Event          string `json:"event"`
	ConversationID string `json:"conversation_id"`
	StepUpdate     *struct {
		ConversationID string `json:"conversation_id"`
		StepIndex      *int   `json:"step_index"`
		State          string `json:"state"`
		StepType       string `json:"step_type"`
		TextDelta      string `json:"text_delta"`
		ToolName       string `json:"tool_name"`
		ToolInfo       *struct {
			Name       string          `json:"name"`
			Parameters map[string]any  `json:"parameters"`
			Output     json.RawMessage `json:"output"`
		} `json:"tool_info"`
		Usage *agyUsage `json:"usage"`
	} `json:"step_update"`
	Result *struct {
		ConversationID string    `json:"conversation_id"`
		Status         string    `json:"status"`
		Response       string    `json:"response"`
		Error          string    `json:"error"`
		Usage          *agyUsage `json:"usage"`
	} `json:"result"`
}

type agyUsage struct {
	InputTokens      int64 `json:"input_tokens"`
	OutputTokens     int64 `json:"output_tokens"`
	CacheReadTokens  int64 `json:"cache_read_tokens"`
	CacheWriteTokens int64 `json:"cache_write_tokens"`
}

func prepareAntigravityTurn(_ context.Context, binPath string, in oneshotcli.TurnInput) (*oneshotcli.TurnPlan, error) {
	logFile, err := os.CreateTemp("", "cc-stand-agy-log-*.log")
	if err != nil {
		return nil, fmt.Errorf("antigravity: create log file: %w", err)
	}
	logPath := logFile.Name()
	_ = logFile.Close()

	streamJSON := supportsStreamJSONOutput(binPath)
	args := []string{"-p", in.Prompt}
	if in.Mode == "yolo" {
		args = append(args, "--dangerously-skip-permissions")
	}
	if streamJSON {
		args = append(args, "--output-format", "stream-json")
	}
	if m := strings.TrimSpace(in.Model); m != "" && m != "auto" {
		args = append(args, "--model", m)
	}
	args = append(args, "--print-timeout", (24 * time.Hour).String(), "--log-file", logPath)
	if in.IsResume && in.SessionID != "" {
		args = append(args, "--conversation", in.SessionID)
	}
	if in.WorkDir != "" {
		args = append(args, "--add-dir", filepath.Clean(in.WorkDir))
	}

	var (
		sessionID     = in.SessionID
		plainLines    []string
		streamText    strings.Builder
		finalResponse string
		resultErr     string
		sawJSONEvent  bool
		toolSeen      = map[int]bool{}
		toolDone      = map[int]bool{}
		usageByStep   = map[int]agyUsage{}
		resultUsage   *agyUsage
	)

	return &oneshotcli.TurnPlan{
		Args: args,
		Cleanup: func() {
			_ = os.Remove(logPath)
		},
		OnLine: func(line string, emit func(agentruntime.Event)) bool {
			trimmed := strings.TrimSpace(line)
			if trimmed == "" {
				if !sawJSONEvent && !streamJSON {
					plainLines = append(plainLines, "")
				}
				return false
			}
			var evt agyStreamEvent
			if strings.HasPrefix(trimmed, "{") && json.Unmarshal([]byte(trimmed), &evt) == nil && (evt.Event != "" || evt.StepUpdate != nil || evt.Result != nil) {
				sawJSONEvent = true
				if evt.ConversationID != "" {
					sessionID = evt.ConversationID
				}
				if su := evt.StepUpdate; su != nil {
					if su.ConversationID != "" {
						sessionID = su.ConversationID
					}
					if su.TextDelta != "" {
						streamText.WriteString(su.TextDelta)
						emit(agentruntime.Event{Type: agentruntime.EventText, Content: su.TextDelta, SessionID: sessionID})
					}
					if su.StepIndex != nil && su.StepType == "tool" {
						idx := *su.StepIndex
						callID := fmt.Sprintf("agy-step-%d", idx)
						tName := su.ToolName
						if tName == "" && su.ToolInfo != nil {
							tName = su.ToolInfo.Name
						}
						if !toolSeen[idx] && tName != "" {
							toolSeen[idx] = true
							var inputStr string
							if su.ToolInfo != nil && len(su.ToolInfo.Parameters) > 0 {
								if b, merr := json.Marshal(su.ToolInfo.Parameters); merr == nil {
									inputStr = string(b)
								}
							}
							emit(agentruntime.Event{Type: agentruntime.EventToolUse, ToolName: tName, ToolCallID: callID, ToolInput: inputStr, SessionID: sessionID})
						}
						if strings.EqualFold(su.State, "done") && !toolDone[idx] {
							toolDone[idx] = true
							var outStr string
							if su.ToolInfo != nil && len(su.ToolInfo.Output) > 0 {
								if json.Unmarshal(su.ToolInfo.Output, &outStr) != nil {
									outStr = string(su.ToolInfo.Output)
								}
							}
							emit(agentruntime.Event{Type: agentruntime.EventToolResult, ToolCallID: callID, ToolResult: outStr, SessionID: sessionID})
						}
					}
					if su.StepIndex != nil && strings.EqualFold(su.State, "done") && su.Usage != nil {
						usageByStep[*su.StepIndex] = *su.Usage
					}
				}
				if res := evt.Result; res != nil {
					if res.ConversationID != "" {
						sessionID = res.ConversationID
					}
					if res.Usage != nil {
						resultUsage = res.Usage
					}
					if res.Response != "" {
						finalResponse = res.Response
						if streamText.Len() == 0 {
							emit(agentruntime.Event{Type: agentruntime.EventText, Content: res.Response, SessionID: sessionID})
						}
					}
					st := strings.ToUpper(strings.TrimSpace(res.Status))
					if st != "" && st != "SUCCESS" && st != "COMPLETED" {
						resultErr = res.Error
						if resultErr == "" {
							resultErr = "agy status " + res.Status
						}
					}
				}
				return false
			}

			plainLines = append(plainLines, line)
			emit(agentruntime.Event{Type: agentruntime.EventText, Content: line + "\n", SessionID: sessionID})
			return false
		},
		Finalize: func(exitErr error, cancelled bool, stderr string, _ func(agentruntime.Event)) oneshotcli.TurnOutcome {
			logBytes, _ := os.ReadFile(logPath)
			if sessionID == "" && len(logBytes) > 0 {
				if matches := agyConversationIDRe.FindAllSubmatch(logBytes, -1); len(matches) > 0 {
					sessionID = string(matches[len(matches)-1][1])
				}
			}
			if cancelled {
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: errors.New("antigravity turn cancelled")}
			}
			if len(logBytes) > 0 && agyPrintTimeoutRe.Match(logBytes) {
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: errors.New("antigravity: print mode timed out")}
			}
			if resultErr != "" {
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: fmt.Errorf("antigravity: %s", resultErr)}
			}

			var content string
			if sawJSONEvent {
				content = finalResponse
				if content == "" {
					content = streamText.String()
				}
			} else {
				content = strings.TrimSpace(strings.Join(plainLines, "\n"))
			}

			if exitErr != nil && content == "" {
				msg := exitErr.Error()
				if len(logBytes) > 0 {
					if m := agyProviderErrorRe.FindAllSubmatch(logBytes, -1); len(m) > 0 {
						msg = string(m[len(m)-1][1])
					}
				}
				if stderr != "" && !strings.Contains(msg, stderr) {
					msg = msg + ": " + stderr
				}
				return oneshotcli.TurnOutcome{SessionID: sessionID, Err: fmt.Errorf("antigravity: %s", msg)}
			}
			if content == "" && len(logBytes) > 0 {
				if m := agyProviderErrorRe.FindAllSubmatch(logBytes, -1); len(m) > 0 {
					return oneshotcli.TurnOutcome{SessionID: sessionID, Err: fmt.Errorf("antigravity: %s", strings.TrimSpace(string(m[len(m)-1][1])))}
				}
			}

			var total agyUsage
			if len(usageByStep) > 0 {
				for _, u := range usageByStep {
					total.InputTokens += u.InputTokens
					total.OutputTokens += u.OutputTokens
					total.CacheReadTokens += u.CacheReadTokens
					total.CacheWriteTokens += u.CacheWriteTokens
				}
			} else if resultUsage != nil {
				total = *resultUsage
			}
			return oneshotcli.TurnOutcome{
				SessionID:        sessionID,
				Content:          content,
				InputTokens:      total.InputTokens,
				OutputTokens:     total.OutputTokens,
				CacheReadTokens:  total.CacheReadTokens,
				CacheWriteTokens: total.CacheWriteTokens,
			}
		},
	}, nil
}
