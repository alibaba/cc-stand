package codex

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const codexAppRequestTimeout = 10 * time.Second

var codexAppNativeTurnIDPattern = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// Native App operations share the subprocess configuration's home priority:
// explicit codex_home, then the last configured/provider/session CODEX_HOME,
// then the inherited process environment and the user's default directory.
func (a *Agent) appSessionConfig() sessionStartConfig {
	cfg := a.sessionStartConfig()
	home := strings.TrimSpace(cfg.codexHome)
	if home == "" {
		overridden := false
		for _, entry := range cfg.extraEnv {
			if value, ok := strings.CutPrefix(entry, "CODEX_HOME="); ok {
				home, overridden = strings.TrimSpace(value), true
			}
		}
		if !overridden {
			home = resolveCodexHomeDir("")
		} else if home == "" {
			if userHome, err := os.UserHomeDir(); err == nil {
				home = filepath.Join(userHome, ".codex")
			}
		}
	}
	if home != "" && !filepath.IsAbs(home) {
		home = filepath.Join(cfg.workDir, home)
	}
	cfg.codexHome = canonicalCodexCWD(home)
	return cfg
}

// InspectAppSession verifies a live Desktop owner without acquiring a writer
// or changing the original thread. Active is a valid binding target.
func (a *Agent) InspectAppSession(ctx context.Context, sessionID string) (agentruntime.AppSessionStatus, error) {
	ctx, cancel := context.WithTimeout(ctx, codexAppRequestTimeout)
	defer cancel()
	_, _, state, closeClient, err := a.openAppSession(ctx, sessionID)
	if err != nil {
		return agentruntime.AppSessionStatus{State: "blocked"}, err
	}
	defer closeClient()
	return agentruntime.AppSessionStatus{State: codexAppSessionState(state)}, nil
}

// DeliverAppTurn uses only the original Desktop owner. It returns when the
// owner accepts the turn; it does not monitor, interrupt, or close that turn.
func (a *Agent) DeliverAppTurn(ctx context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	input, err := codexAppEventInput(eventID, prompt)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	ctx, cancel := context.WithTimeout(ctx, codexAppRequestTimeout)
	defer cancel()
	cfg := a.appSessionConfig()
	client, ownerID, state, closeClient, err := openCodexAppSession(ctx, sessionID, cfg.workDir, cfg.codexHome)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	defer closeClient()
	switch codexAppSessionState(state) {
	case "busy":
		return agentruntime.AppTurnReceipt{State: "busy"}, nil
	case "blocked":
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App thread is not available for a new turn")
	}
	if receipt, err := findCodexAppEventAndQueue(ctx, state, cfg.codexHome, sessionID, input); err != nil || receipt.State == "accepted" || receipt.State == "queued" {
		return receipt, err
	}
	// Once startTurn is called even a transport error may follow a successful
	// remote write. There is no safe local retry or background-resume fallback.
	turnID, err := client.startTurn(ctx, strings.TrimSpace(sessionID), ownerID, input)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, fmt.Errorf("codex App start turn: %w", err)
	}
	return agentruntime.AppTurnReceipt{State: "accepted", TurnID: turnID}, nil
}

// FindAppTurn reconciles only exact original input in the exact thread. Missing
// history, missing inputs, and unmatched events are unknown, never not_found.
func (a *Agent) FindAppTurn(ctx context.Context, sessionID, eventID, prompt string) (agentruntime.AppTurnReceipt, error) {
	input, err := codexAppEventInput(eventID, prompt)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	ctx, cancel := context.WithTimeout(ctx, codexAppRequestTimeout)
	defer cancel()
	cfg := a.appSessionConfig()
	_, _, state, closeClient, err := openCodexAppSession(ctx, sessionID, cfg.workDir, cfg.codexHome)
	if err != nil {
		return agentruntime.AppTurnReceipt{State: "unknown"}, err
	}
	defer closeClient()
	return findCodexAppEventAndQueue(ctx, state, cfg.codexHome, sessionID, input)
}

// openAppSession owns one short-lived follower connection. Neither this helper
// nor its cleanup creates a session, obtains a writer, or cancels an App turn.
func (a *Agent) openAppSession(ctx context.Context, sessionID string) (*codexDesktopIPCClient, string, codexDesktopConversationState, func(), error) {
	cfg := a.appSessionConfig()
	return openCodexAppSession(ctx, sessionID, cfg.workDir, cfg.codexHome)
}

func openCodexAppSession(ctx context.Context, sessionID, workDir, codexHome string) (*codexDesktopIPCClient, string, codexDesktopConversationState, func(), error) {
	var state codexDesktopConversationState
	if codexHome == "" {
		return nil, "", state, nil, errors.New("codex App home directory is unavailable")
	}
	sessionID = strings.TrimSpace(sessionID)
	if sessionID == "" {
		return nil, "", state, nil, errors.New("codex App thread id is required")
	}
	wantCWD := canonicalCodexCWD(workDir)
	if wantCWD == "" {
		return nil, "", state, nil, errors.New("codex App work directory is required")
	}
	client, err := dialCodexDesktopIPC(ctx, codexDesktopIPCPath(codexHome))
	if err != nil {
		return nil, "", state, nil, err
	}
	// Close on cancellation also unblocks a large start request whose socket
	// write is stalled. The callback lives only for this short connection.
	stopCancel := context.AfterFunc(ctx, func() { _ = client.Close() })
	ownerID := ""
	cleanup := func() {
		stopCancel()
		if ownerID != "" {
			_ = client.setFollowing(sessionID, ownerID, false)
		}
		_ = client.Close()
	}
	if deadline, ok := ctx.Deadline(); ok {
		_ = client.conn.SetDeadline(deadline)
	}
	ownerID, err = client.findThreadOwner(ctx, sessionID)
	if err != nil {
		cleanup()
		return nil, "", state, nil, err
	}
	snapshot, err := client.snapshot(ctx, sessionID, ownerID)
	if err != nil {
		cleanup()
		return nil, "", state, nil, err
	}
	if err := json.Unmarshal(snapshot.State, &state); err != nil {
		cleanup()
		return nil, "", state, nil, fmt.Errorf("codex App decode thread snapshot: %w", err)
	}
	if strings.TrimSpace(state.ID) != sessionID || canonicalCodexCWD(state.CWD) != wantCWD {
		cleanup()
		return nil, "", state, nil, errors.New("codex App thread identity or work directory does not match")
	}
	return client, ownerID, state, cleanup, nil
}

func codexAppSessionState(state codexDesktopConversationState) string {
	switch strings.TrimSpace(state.ThreadRuntimeStatus.Type) {
	case "idle":
		return "idle"
	case "active":
		return "busy"
	default:
		return "blocked"
	}
}

func codexAppEventInput(eventID, prompt string) (string, error) {
	eventID = strings.TrimSpace(eventID)
	if eventID == "" || strings.TrimSpace(prompt) == "" {
		return "", errors.New("codex App event id and prompt are required")
	}
	digest := sha256.Sum256([]byte(prompt))
	marker, err := json.Marshal(struct {
		Version      int    `json:"version"`
		EventID      string `json:"event_id"`
		PromptSHA256 string `json:"prompt_sha256"`
	}{Version: 1, EventID: eventID, PromptSHA256: hex.EncodeToString(digest[:])})
	if err != nil {
		return "", fmt.Errorf("codex App encode event marker: %w", err)
	}
	return "<cc-stand-app-event>" + string(marker) + "</cc-stand-app-event>\n" + prompt, nil
}

func findCodexAppEvent(state codexDesktopConversationState, input string) (agentruntime.AppTurnReceipt, error) {
	matchedID := ""
	ambiguous := false
	consider := func(turn codexDesktopTurn) {
		if turn.id() == "" || !codexAppTurnMatchesInput(turn, input) {
			return
		}
		if matchedID != "" && matchedID != turn.id() {
			ambiguous = true
		}
		matchedID = turn.id()
	}
	for _, turn := range state.Turns {
		consider(turn)
	}
	if state.TurnHistory != nil && state.TurnHistory.Kind == "canonical" {
		for _, raw := range state.TurnHistory.History.EntitiesByKey {
			var turn codexDesktopTurn
			if json.Unmarshal(raw, &turn) == nil {
				consider(turn)
			}
		}
	}
	if ambiguous {
		return agentruntime.AppTurnReceipt{State: "unknown"}, errors.New("codex App event matches more than one turn")
	}
	if matchedID != "" {
		return agentruntime.AppTurnReceipt{State: "accepted", TurnID: matchedID}, nil
	}
	return agentruntime.AppTurnReceipt{State: "unknown"}, nil
}

func codexAppTurnMatchesInput(turn codexDesktopTurn, input string) bool {
	if len(turn.Params.Input) > 0 {
		return len(turn.Params.Input) == 1 && turn.Params.Input[0].Type == "text" && turn.Params.Input[0].Text == input
	}
	// Consumed native Queue turns can retain an empty params.input. Only the
	// first authoritative user message and an actual native turn ID prove this
	// layout; UI-local IDs, later messages and tool/assistant echoes cannot.
	if !codexAppNativeTurnIDPattern.MatchString(turn.TurnID) || len(turn.Items) == 0 || turn.Items[0].Type != "userMessage" {
		return false
	}
	content := turn.Items[0].Content
	return len(content) == 1 && content[0].Type == "text" && content[0].Text == input
}

var _ agentruntime.AppSessionMessenger = (*Agent)(nil)
