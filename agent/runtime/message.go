package agentruntime

import (
	"fmt"
	"log/slog"
	"path/filepath"
	"strings"
	"time"
)

const workspaceArtifactRoot = ".cc-stand"

// WorkspaceAttachmentDir returns the cc-stand-owned staging directory for
// file attachments inside an agent workspace. Writers must use
// WriteWorkspaceAttachment so workspace-controlled links are rejected.
func WorkspaceAttachmentDir(workDir string) string {
	return filepath.Join(workDir, workspaceArtifactRoot, "attachments")
}

// WorkspaceImageDir returns the cc-stand-owned staging directory for images
// inside an agent workspace. Writers must use WriteWorkspaceImage so
// workspace-controlled links are rejected.
func WorkspaceImageDir(workDir string) string {
	return filepath.Join(workDir, workspaceArtifactRoot, "images")
}

// MergeEnv returns base env with entries from extra overriding same-key entries.
// An extra entry without "=" is a tombstone that removes that key without
// adding a replacement. When extra contains the same key more than once, the
// last entry wins. This prevents inherited role-specific variables from leaking
// into child agent processes without reintroducing duplicate-key ambiguity.
func MergeEnv(base, extra []string) []string {
	last := make(map[string]int, len(extra))
	for i, e := range extra {
		k, _, _ := strings.Cut(e, "=")
		last[k] = i
	}
	merged := make([]string, 0, len(base)+len(extra))
	for _, e := range base {
		if k, _, ok := strings.Cut(e, "="); ok {
			if _, overridden := last[k]; overridden {
				continue
			}
		}
		merged = append(merged, e)
	}
	for i, e := range extra {
		k, _, hasValue := strings.Cut(e, "=")
		if last[k] != i || !hasValue {
			continue
		}
		merged = append(merged, e)
	}
	return merged
}

// ImageAttachment represents an image sent by the user.
type ImageAttachment struct {
	MimeType string // e.g. "image/png", "image/jpeg"
	Data     []byte // raw image bytes
	FileName string // original filename (optional)
}

// FileAttachment represents a file (PDF, doc, spreadsheet, etc.) sent by the user.
type FileAttachment struct {
	MimeType string // e.g. "application/pdf", "text/plain"
	Data     []byte // raw file bytes
	FileName string // original filename
}

// SaveFilesToDisk saves file attachments to workDir/.cc-stand/attachments/
// and returns the list of absolute file paths. Agents can reference these paths
// in their prompts so the CLI can read them with built-in tools.
//
// The attachment FileName is treated as untrusted user input (it comes from
// the IM/HTTP upload metadata) and is sanitized to a basename before being
// joined into attachDir. Without this, FileName="../../escape.txt" was
// written to workDir/escape.txt — outside the intended attachments
// directory.
func SaveFilesToDisk(workDir string, files []FileAttachment) []string {
	if len(files) == 0 {
		return nil
	}
	var paths []string
	for i, f := range files {
		fname := sanitizeAttachmentFileName(f.FileName)
		if fname == "" {
			fname = fmt.Sprintf("file_%d_%d", time.Now().UnixMilli(), i)
		}
		fpath, err := WriteWorkspaceAttachment(workDir, fname, f.Data)
		if err != nil {
			slog.Error("SaveFilesToDisk: write failed", "error", err)
			continue
		}
		paths = append(paths, fpath)
		slog.Debug("SaveFilesToDisk: file saved", "path", fpath, "name", f.FileName, "mime", f.MimeType, "size", len(f.Data))
	}
	return paths
}

// sanitizeAttachmentFileName reduces a user-supplied attachment filename to a
// safe basename suitable for joining into an attachment directory. It strips
// any directory components (both `/` and `\`, the latter so Linux strips
// Windows-style paths too) and rejects parent / current-directory references.
// Returns "" when the input cannot produce a safe basename, so callers can
// fall back to a generated name.
func sanitizeAttachmentFileName(name string) string {
	// Normalize backslashes to forward slashes so filepath.Base on any OS
	// strips Windows-style separators in attacker-supplied paths too.
	name = filepath.ToSlash(name)
	name = strings.ReplaceAll(name, "\\", "/")
	name = filepath.Base(name)
	if name == "" || name == "." || name == ".." {
		return ""
	}
	return name
}

// AppendFileRefs appends file path references to a prompt string.
func AppendFileRefs(prompt string, filePaths []string) string {
	if len(filePaths) == 0 {
		return prompt
	}
	if prompt == "" {
		prompt = "Please analyze the attached file(s)."
	}
	return prompt + "\n\n(Files saved locally, please read them: " + strings.Join(filePaths, ", ") + ")"
}

// EventType distinguishes different kinds of agent output.
type EventType string

const (
	EventUsage             EventType = "usage"
	EventText              EventType = "text"               // intermediate or final text
	EventToolUse           EventType = "tool_use"           // tool invocation info
	EventToolResult        EventType = "tool_result"        // tool execution result
	EventResult            EventType = "result"             // final aggregated result
	EventError             EventType = "error"              // error occurred
	EventPermissionRequest EventType = "permission_request" // agent requests permission via stdio protocol
	EventThinking          EventType = "thinking"           // thinking/processing status
)

// UserQuestion represents a structured question from AskUserQuestion.
type UserQuestion struct {
	Question    string               `json:"question"`
	Header      string               `json:"header"`
	Options     []UserQuestionOption `json:"options"`
	MultiSelect bool                 `json:"multiSelect"`
}

// UserQuestionOption is one choice in a UserQuestion.
type UserQuestionOption struct {
	Label       string `json:"label"`
	Description string `json:"description"`
}

// Event represents a single piece of agent output streamed back to the engine.
type Event struct {
	Type                     EventType
	Usage                    *TokenUsageSnapshot `json:"usage,omitempty"`
	Content                  string
	ToolName                 string         // populated for EventToolUse, EventPermissionRequest
	ToolCallID               string         // stable adapter call/item ID shared by tool_use and tool_result
	ToolInput                string         // human-readable summary of tool input
	ToolInputRaw             map[string]any // raw tool input (for EventPermissionRequest, used in allow response)
	ToolResult               string         // populated for EventToolResult
	ToolStatus               string         // optional status for EventToolResult (e.g. completed/failed)
	ToolExitCode             *int           // optional exit code for EventToolResult
	ToolSuccess              *bool          // optional success flag for EventToolResult
	SessionID                string         // agent-managed session ID for conversation continuity
	RequestID                string         // unique request ID for EventPermissionRequest
	Questions                []UserQuestion // populated when ToolName == "AskUserQuestion"
	Done                     bool
	Error                    error
	InputTokens              int // token usage from agent result events
	OutputTokens             int
	CacheCreationInputTokens int            // cache-write tokens (new content written to cache)
	CacheReadInputTokens     int            // cache-read tokens (prior context retrieved from cache)
	Metadata                 map[string]any // optional metadata from agent (e.g. compaction_continue)
	Synthetic                bool           // true if this is a synthetic/generated message (not from real user)
}

// IsNoiseEvent returns true if the event is an empty streaming marker
// with no substantive content — e.g. an empty text chunk, an empty
// thinking frame, or a tool_result with no output. These waste context
// when forwarded to the proxy agent and clutter the event timeline.
func IsNoiseEvent(evt Event) bool {
	switch evt.Type {
	case EventText:
		return strings.TrimSpace(evt.Content) == ""
	case EventThinking:
		return strings.TrimSpace(evt.Content) == ""
	case EventToolResult:
		return strings.TrimSpace(evt.ToolResult) == "" &&
			strings.TrimSpace(evt.Content) == "" &&
			strings.TrimSpace(evt.ToolStatus) == "" &&
			evt.ToolExitCode == nil &&
			evt.ToolSuccess == nil &&
			evt.Error == nil
	default:
		return false
	}
}

// HistoryEntry is one turn in a conversation.
type HistoryEntry struct {
	Role      string    `json:"role"` // "user" or "assistant"
	Content   string    `json:"content"`
	Timestamp time.Time `json:"timestamp"`
}

// AgentSessionInfo describes one session as reported by the agent backend.
type AgentSessionInfo struct {
	ID           string
	Title        string
	Summary      string
	MessageCount int
	ModifiedAt   time.Time
	GitBranch    string
	// CWD is the provider-recorded working directory. An empty value means the
	// backend cannot report it; callers must not silently substitute another
	// workspace when deciding whether a session is adoptable.
	CWD string
	// Status is one of unknown, idle, running, or failed. Unknown is explicit:
	// many transcript-only providers cannot prove whether another live writer
	// currently owns the session.
	Status    string
	Resumable bool
	Source    string
	// Transport identifies an adapter-specific continuation path when resuming
	// this provider session cannot safely use the adapter's default transport.
	// It is opaque to bridge callers and must only be passed back to an adapter
	// that explicitly implements ExternalSessionStarter.
	Transport string
}

const (
	AgentSessionStatusUnknown = "unknown"
	AgentSessionStatusIdle    = "idle"
	AgentSessionStatusRunning = "running"
	AgentSessionStatusFailed  = "failed"
)
