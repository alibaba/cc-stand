package qoder

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	qoderGenericSessionTitle       = "Empty conversation"
	qoderSessionTitleMaxRunes      = 80
	qoderSessionSummaryMaxRunes    = 240
	qoderTranscriptMaxLineBytes    = 8 * 1024 * 1024
	qoderTranscriptMaxProjectDirs  = 2048
	qoderTranscriptReadTimeout     = 500 * time.Millisecond
	qoderCCStandProxySessionSource = "cc-stand-proxy"
)

type qoderTranscriptMetadata struct {
	firstPrompt  string
	latestPrompt string
	messageCount int
	modifiedAt   time.Time
	gitBranch    string
	proxySession bool
}

type qoderTranscriptAccess struct {
	ctx         context.Context
	unavailable bool
}

// enrichQoderSessionInfo keeps ACP as the identity and resumability authority,
// but fills in the metadata that Qoder 1.1.x often omits from session/list.
// Transcript reads are best-effort and never make an otherwise valid ACP row
// undiscoverable.
func enrichQoderSessionInfo(info agentruntime.AgentSessionInfo, rawCWD string) agentruntime.AgentSessionInfo {
	return enrichQoderSessionInfoWithAccess(info, rawCWD, nil)
}

func enrichQoderSessionInfoWithAccess(info agentruntime.AgentSessionInfo, rawCWD string, access *qoderTranscriptAccess) agentruntime.AgentSessionInfo {
	providerMarksProxy := isCCStandProxyTurn(info.Title) || isCCStandProxyTurn(info.Summary)
	if providerMarksProxy {
		// The provider already returned exact cc-stand provenance. Avoid touching
		// its transcript at all; launchd may spend seconds obtaining a denial for
		// each protected file even though no metadata is needed to classify it.
		info.Source = qoderCCStandProxySessionSource
		info.Title = "cc-stand Proxy"
		info.Summary = ""
		return info
	}
	metadata := qoderTranscriptMetadata{}
	ok := false
	if access == nil {
		metadata, ok, _ = readQoderTranscriptMetadataWithStatus(rawCWD, info.ID)
	} else if !access.unavailable {
		metadata, ok, access.unavailable = readQoderTranscriptMetadataBounded(access.ctx, rawCWD, info.ID)
	}
	if ok {
		info.MessageCount = metadata.messageCount
		info.GitBranch = metadata.gitBranch
		if info.ModifiedAt.IsZero() || metadata.modifiedAt.After(info.ModifiedAt) {
			info.ModifiedAt = metadata.modifiedAt
		}
		if metadata.proxySession {
			// Bridge owns the Proxy/Execution product boundary. This provenance
			// marker lets it hide historical Proxy sessions even after their ids
			// have rotated out of the current state slot.
			info.Source = qoderCCStandProxySessionSource
			info.Title = "cc-stand Proxy"
			info.Summary = ""
			return info
		}
	}
	providerTitle := strings.TrimSpace(info.Title)
	if isGenericQoderSessionTitle(providerTitle, info.ID) && ok {
		providerTitle = metadata.firstPrompt
	}
	info.Title = compactQoderSessionText(providerTitle, qoderSessionTitleMaxRunes)
	if ok && strings.TrimSpace(metadata.latestPrompt) != "" {
		info.Summary = compactQoderSessionText(metadata.latestPrompt, qoderSessionSummaryMaxRunes)
	} else {
		info.Summary = info.Title
	}
	if ok && info.Source == "acp" {
		info.Source = "acp+transcript"
	}
	return info
}

func isGenericQoderSessionTitle(title, sessionID string) bool {
	title = strings.TrimSpace(title)
	return title == "" || strings.EqualFold(title, qoderGenericSessionTitle) || title == strings.TrimSpace(sessionID)
}

func compactQoderSessionText(text string, maxRunes int) string {
	text = strings.Join(strings.Fields(strings.TrimSpace(text)), " ")
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(text)
	if len(runes) <= maxRunes {
		return text
	}
	if maxRunes == 1 {
		return "…"
	}
	return string(runes[:maxRunes-1]) + "…"
}

func readQoderTranscriptMetadata(rawCWD, sessionID string) (qoderTranscriptMetadata, bool) {
	metadata, ok, _ := readQoderTranscriptMetadataWithStatus(rawCWD, sessionID)
	return metadata, ok
}

func readQoderTranscriptMetadataWithStatus(rawCWD, sessionID string) (qoderTranscriptMetadata, bool, bool) {
	return readQoderTranscriptMetadataWithContext(context.Background(), rawCWD, sessionID)
}

func readQoderTranscriptMetadataBounded(parent context.Context, rawCWD, sessionID string) (qoderTranscriptMetadata, bool, bool) {
	if parent == nil {
		parent = context.Background()
	}
	ctx, cancel := context.WithTimeout(parent, qoderTranscriptReadTimeout)
	defer cancel()
	type result struct {
		metadata    qoderTranscriptMetadata
		ok          bool
		unavailable bool
	}
	done := make(chan result, 1)
	go func() {
		metadata, ok, unavailable := readQoderTranscriptMetadataWithContext(ctx, rawCWD, sessionID)
		done <- result{metadata: metadata, ok: ok, unavailable: unavailable}
	}()
	select {
	case value := <-done:
		return value.metadata, value.ok, value.unavailable
	case <-ctx.Done():
		// Metadata is optional. One OS-level open may still be completing, but the
		// buffered result and context checks ensure it cannot hold the catalog or
		// continue scanning aliases after it returns.
		return qoderTranscriptMetadata{}, false, true
	}
}

func readQoderTranscriptMetadataWithContext(ctx context.Context, rawCWD, sessionID string) (qoderTranscriptMetadata, bool, bool) {
	for _, path := range qoderTranscriptCandidatePaths(rawCWD, sessionID) {
		select {
		case <-ctx.Done():
			return qoderTranscriptMetadata{}, false, true
		default:
		}
		metadata, ok, err := parseQoderTranscriptMetadata(path, rawCWD, sessionID)
		if ok {
			return metadata, true, false
		}
		select {
		case <-ctx.Done():
			return qoderTranscriptMetadata{}, false, true
		default:
		}
		// A protected canonical transcript is authoritative enough to stop the
		// fallback search. Continuing would turn one expected launchd denial into
		// an O(sessions × projects) scan of unrelated private transcripts.
		if os.IsPermission(err) {
			return qoderTranscriptMetadata{}, false, true
		}
	}
	return qoderTranscriptMetadata{}, false, false
}

func parseQoderTranscriptMetadata(path, rawCWD, sessionID string) (qoderTranscriptMetadata, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return qoderTranscriptMetadata{}, false, err
	}
	defer f.Close()
	stat, err := f.Stat()
	if err != nil {
		return qoderTranscriptMetadata{}, false, err
	}

	metadata := qoderTranscriptMetadata{modifiedAt: stat.ModTime()}
	transcriptCWD := ""
	transcriptSessionID := ""
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 64*1024), qoderTranscriptMaxLineBytes)
	for scanner.Scan() {
		line := scanner.Bytes()
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		var entry struct {
			Type      string `json:"type"`
			SessionID string `json:"sessionId"`
			CWD       string `json:"cwd"`
			GitBranch string `json:"gitBranch"`
			Message   struct {
				Content []struct {
					Type string `json:"type"`
				} `json:"content"`
			} `json:"message"`
			HumanInput *struct {
				Text string `json:"text"`
			} `json:"humanInput"`
		}
		if json.Unmarshal(line, &entry) != nil {
			continue
		}
		if transcriptSessionID == "" && strings.TrimSpace(entry.SessionID) != "" {
			transcriptSessionID = strings.TrimSpace(entry.SessionID)
		}
		if transcriptCWD == "" && strings.TrimSpace(entry.CWD) != "" {
			transcriptCWD = strings.TrimSpace(entry.CWD)
		}
		if strings.TrimSpace(entry.GitBranch) != "" {
			metadata.gitBranch = strings.TrimSpace(entry.GitBranch)
		}
		if entry.Type == "assistant" {
			for _, content := range entry.Message.Content {
				if content.Type == "text" {
					metadata.messageCount++
					break
				}
			}
		}
		if entry.Type != "user" || entry.HumanInput == nil || strings.TrimSpace(entry.HumanInput.Text) == "" {
			continue
		}
		metadata.messageCount++
		prompt := strings.TrimSpace(entry.HumanInput.Text)
		if metadata.firstPrompt == "" {
			metadata.firstPrompt = prompt
			metadata.proxySession = isCCStandProxyTurn(prompt)
		}
		metadata.latestPrompt = prompt
	}
	if err := scanner.Err(); err != nil {
		return qoderTranscriptMetadata{}, false, err
	}
	if transcriptSessionID != strings.TrimSpace(sessionID) {
		return qoderTranscriptMetadata{}, false, nil
	}
	if transcriptCWD == "" {
		return qoderTranscriptMetadata{}, false, nil
	}
	wantCWD, err := canonicalQoderWorkDir(rawCWD)
	if err != nil {
		return qoderTranscriptMetadata{}, false, nil
	}
	gotCWD, err := canonicalQoderWorkDir(transcriptCWD)
	if err != nil || gotCWD != wantCWD {
		return qoderTranscriptMetadata{}, false, nil
	}
	return metadata, true, nil
}

func qoderTranscriptPath(rawCWD, sessionID string) string {
	paths := qoderTranscriptCandidatePaths(rawCWD, sessionID)
	if len(paths) == 0 {
		return ""
	}
	return paths[0]
}

func qoderTranscriptCandidatePaths(rawCWD, sessionID string) []string {
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" || sessionID == "." || sessionID == ".." || filepath.Base(sessionID) != sessionID || strings.ContainsAny(sessionID, `/\\`) {
		return nil
	}
	homeDir, err := os.UserHomeDir()
	if err != nil || strings.TrimSpace(homeDir) == "" {
		return nil
	}
	projectsDir := filepath.Join(homeDir, ".qoder", "projects")
	projectKey := strings.NewReplacer("/", "-", "\\", "-").Replace(filepath.Clean(rawCWD))
	direct := filepath.Join(projectsDir, projectKey, sessionID+".jsonl")
	out := []string{direct}
	// Qoder's project-directory spelling is provider-owned and has changed for
	// macOS /var aliases. Fall back to the exact transcript basename across a
	// bounded set of project directories, then validate the transcript's own cwd
	// and session id before accepting it.
	entries, err := os.ReadDir(projectsDir)
	if err != nil {
		return out
	}
	for index, entry := range entries {
		if index >= qoderTranscriptMaxProjectDirs {
			break
		}
		if !entry.IsDir() {
			continue
		}
		candidate := filepath.Join(projectsDir, entry.Name(), sessionID+".jsonl")
		if candidate != direct {
			out = append(out, candidate)
		}
	}
	return out
}

func isCCStandProxyTurn(prompt string) bool {
	prompt = strings.TrimSpace(prompt)
	if prompt == "" {
		return false
	}
	if strings.HasPrefix(prompt, "{") {
		var envelope struct {
			Protocol    string          `json:"protocol"`
			BridgeState json.RawMessage `json:"bridge_state"`
		}
		if json.Unmarshal([]byte(prompt), &envelope) == nil &&
			(envelope.Protocol == "cc-stand/turn-input-v2" || envelope.Protocol == "cc-stand/turn-input-v3") &&
			len(bytes.TrimSpace(envelope.BridgeState)) > 0 &&
			!bytes.Equal(bytes.TrimSpace(envelope.BridgeState), []byte("null")) {
			return true
		}
	}
	if !strings.HasPrefix(prompt, "<cc_stand_turn_input") {
		return false
	}
	openingEnd := strings.IndexByte(prompt, '>')
	if openingEnd < 0 {
		return false
	}
	opening := prompt[:openingEnd+1]
	return strings.Contains(opening, `protocol="cc-stand/turn-input-v1"`) ||
		strings.Contains(opening, `protocol='cc-stand/turn-input-v1'`)
}
