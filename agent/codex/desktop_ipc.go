package codex

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const (
	// codexDesktopIPCTransport is deliberately adapter-owned opaque metadata.
	// bridge persists it but must not interpret or synthesize it.
	codexDesktopIPCTransport = "codex-desktop-ipc"

	// Codex Desktop currently caps IPC frames at 256 MiB. cc-stand accepts a
	// smaller bound so a corrupt peer cannot force an unbounded allocation.
	codexDesktopIPCMaxFrame = 64 * 1024 * 1024

	codexDesktopIPCInitializeVersion       = 0
	codexDesktopIPCOwnerDiscoveryVersion   = 1
	codexDesktopIPCFollowingChangedVersion = 1
	codexDesktopIPCStartTurnVersion        = 2
)

var codexDesktopIPCCallSequence atomic.Uint64

type codexDesktopIPCMessage struct {
	Type              string          `json:"type"`
	RequestID         string          `json:"requestId"`
	SourceClientID    string          `json:"sourceClientId"`
	TargetClientID    string          `json:"targetClientId"`
	TargetClientIDs   []string        `json:"targetClientIds"`
	Version           int             `json:"version"`
	Method            string          `json:"method"`
	Params            json.RawMessage `json:"params"`
	ResultType        string          `json:"resultType"`
	Result            json.RawMessage `json:"result"`
	Error             string          `json:"error"`
	HandledByClientID string          `json:"handledByClientId"`
}

type codexDesktopIPCRemoteError struct {
	Method string
	Code   string
}

func (e *codexDesktopIPCRemoteError) Error() string {
	if e == nil {
		return "codex Desktop IPC error"
	}
	return fmt.Sprintf("codex Desktop IPC %s: %s", e.Method, e.Code)
}

func isCodexDesktopNoClient(err error) bool {
	var remote *codexDesktopIPCRemoteError
	return errors.As(err, &remote) && remote.Code == "no-client-found"
}

type codexDesktopIPCSnapshot struct {
	SourceClientID string
	ConversationID string
	Revision       int64
	State          json.RawMessage
}

type codexDesktopIPCSnapshotResult struct {
	Snapshot codexDesktopIPCSnapshot
	Err      error
}

type codexDesktopIPCSnapshotWaiter struct {
	ownerID string
	ch      chan codexDesktopIPCSnapshotResult
}

type codexDesktopIPCClient struct {
	conn     net.Conn
	clientID string

	writeMu sync.Mutex

	pendingMu sync.Mutex
	pending   map[string]chan codexDesktopIPCMessage

	waitersMu sync.Mutex
	waiters   map[string]map[*codexDesktopIPCSnapshotWaiter]struct{}

	stateMu sync.Mutex
	readErr error

	done      chan struct{}
	closeOnce sync.Once
}

func dialCodexDesktopIPC(ctx context.Context, path string) (*codexDesktopIPCClient, error) {
	path = strings.TrimSpace(path)
	if path == "" {
		return nil, errors.New("codex Desktop IPC socket is unavailable; keep Codex Desktop open and refresh the execution list")
	}
	dialer := net.Dialer{}
	conn, err := dialer.DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("codex Desktop IPC connect: %w", err)
	}
	client := &codexDesktopIPCClient{
		conn:     conn,
		clientID: "initializing-client",
		pending:  make(map[string]chan codexDesktopIPCMessage),
		waiters:  make(map[string]map[*codexDesktopIPCSnapshotWaiter]struct{}),
		done:     make(chan struct{}),
	}
	go client.readLoop()
	var initialized struct {
		ClientID string `json:"clientId"`
	}
	if _, err := client.request(ctx, "initialize", codexDesktopIPCInitializeVersion, map[string]any{
		"clientType": "cc-stand",
	}, "", &initialized); err != nil {
		_ = client.Close()
		return nil, fmt.Errorf("codex Desktop IPC initialize: %w", err)
	}
	client.clientID = strings.TrimSpace(initialized.ClientID)
	if client.clientID == "" {
		_ = client.Close()
		return nil, errors.New("codex Desktop IPC initialize returned an empty client id")
	}
	return client, nil
}

func (c *codexDesktopIPCClient) nextRequestID() string {
	return fmt.Sprintf("cc-stand-%d-%d", os.Getpid(), codexDesktopIPCCallSequence.Add(1))
}

func (c *codexDesktopIPCClient) request(
	ctx context.Context,
	method string,
	version int,
	params any,
	targetClientID string,
	out any,
) (string, error) {
	if c == nil || c.conn == nil {
		return "", errors.New("codex Desktop IPC client is not connected")
	}
	requestID := c.nextRequestID()
	responseCh := make(chan codexDesktopIPCMessage, 1)
	c.pendingMu.Lock()
	c.pending[requestID] = responseCh
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.pending, requestID)
		c.pendingMu.Unlock()
	}()
	timeoutMS := int64(5000)
	if deadline, ok := ctx.Deadline(); ok {
		timeoutMS = max(1, time.Until(deadline).Milliseconds())
	}
	message := map[string]any{
		"type":           "request",
		"requestId":      requestID,
		"sourceClientId": c.clientID,
		"version":        version,
		"method":         method,
		"params":         params,
		"timeoutMs":      timeoutMS,
	}
	if targetClientID = strings.TrimSpace(targetClientID); targetClientID != "" {
		message["targetClientId"] = targetClientID
	}
	if err := c.writeMessage(message); err != nil {
		return "", err
	}
	select {
	case response := <-responseCh:
		if response.ResultType != "success" {
			code := strings.TrimSpace(response.Error)
			if code == "" {
				code = "request-failed"
			}
			return "", &codexDesktopIPCRemoteError{Method: method, Code: code}
		}
		if out != nil && len(response.Result) != 0 {
			if err := json.Unmarshal(response.Result, out); err != nil {
				return "", fmt.Errorf("codex Desktop IPC decode %s result: %w", method, err)
			}
		}
		return strings.TrimSpace(response.HandledByClientID), nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-c.done:
		return "", c.connectionError()
	}
}

func (c *codexDesktopIPCClient) writeMessage(message any) error {
	payload, err := json.Marshal(message)
	if err != nil {
		return fmt.Errorf("codex Desktop IPC encode message: %w", err)
	}
	if len(payload) == 0 || len(payload) > codexDesktopIPCMaxFrame {
		return fmt.Errorf("codex Desktop IPC message size %d is outside the supported range", len(payload))
	}
	frame := make([]byte, 4+len(payload))
	binary.LittleEndian.PutUint32(frame[:4], uint32(len(payload)))
	copy(frame[4:], payload)
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	for written := 0; written < len(frame); {
		count, writeErr := c.conn.Write(frame[written:])
		if writeErr != nil {
			return fmt.Errorf("codex Desktop IPC write: %w", writeErr)
		}
		if count == 0 {
			return errors.New("codex Desktop IPC write returned zero bytes")
		}
		written += count
	}
	return nil
}

func (c *codexDesktopIPCClient) readLoop() {
	var loopErr error
	defer func() { c.finishRead(loopErr) }()
	for {
		header := make([]byte, 4)
		if _, err := io.ReadFull(c.conn, header); err != nil {
			loopErr = err
			return
		}
		length := binary.LittleEndian.Uint32(header)
		if length == 0 || length > codexDesktopIPCMaxFrame {
			loopErr = fmt.Errorf("invalid frame length %d", length)
			return
		}
		payload := make([]byte, int(length))
		if _, err := io.ReadFull(c.conn, payload); err != nil {
			loopErr = err
			return
		}
		var message codexDesktopIPCMessage
		if err := json.Unmarshal(payload, &message); err != nil {
			loopErr = fmt.Errorf("decode message: %w", err)
			return
		}
		c.handleMessage(message)
	}
}

func (c *codexDesktopIPCClient) handleMessage(message codexDesktopIPCMessage) {
	switch message.Type {
	case "response":
		c.pendingMu.Lock()
		pending := c.pending[message.RequestID]
		c.pendingMu.Unlock()
		if pending != nil {
			select {
			case pending <- message:
			default:
			}
		}
	case "client-discovery-request":
		// cc-stand is a follower only. It must never claim ownership of a
		// Desktop task when another client is looking for its writer.
		_ = c.writeMessage(map[string]any{
			"type":      "client-discovery-response",
			"requestId": message.RequestID,
			"response":  map[string]any{"canHandle": false},
		})
	case "broadcast":
		if message.Method == "thread-stream-state-changed" {
			c.handleStreamStateChanged(message)
		}
	}
}

func (c *codexDesktopIPCClient) handleStreamStateChanged(message codexDesktopIPCMessage) {
	var params struct {
		ConversationID string `json:"conversationId"`
		HostID         string `json:"hostId"`
		Change         struct {
			Type              string          `json:"type"`
			Revision          int64           `json:"revision"`
			ConversationState json.RawMessage `json:"conversationState"`
		} `json:"change"`
	}
	if json.Unmarshal(message.Params, &params) != nil || params.HostID != "local" ||
		params.Change.Type != "snapshot" || strings.TrimSpace(params.ConversationID) == "" {
		return
	}
	snapshot := codexDesktopIPCSnapshot{
		SourceClientID: strings.TrimSpace(message.SourceClientID),
		ConversationID: strings.TrimSpace(params.ConversationID),
		Revision:       params.Change.Revision,
		State:          append(json.RawMessage(nil), params.Change.ConversationState...),
	}
	c.waitersMu.Lock()
	waiters := make([]*codexDesktopIPCSnapshotWaiter, 0, len(c.waiters[snapshot.ConversationID]))
	for waiter := range c.waiters[snapshot.ConversationID] {
		if waiter.ownerID == "" || waiter.ownerID == snapshot.SourceClientID {
			waiters = append(waiters, waiter)
		}
	}
	c.waitersMu.Unlock()
	for _, waiter := range waiters {
		select {
		case waiter.ch <- codexDesktopIPCSnapshotResult{Snapshot: snapshot}:
		default:
		}
	}
}

func (c *codexDesktopIPCClient) finishRead(err error) {
	c.stateMu.Lock()
	if err != nil && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.EOF) {
		c.readErr = fmt.Errorf("codex Desktop IPC read: %w", err)
	} else if c.readErr == nil {
		c.readErr = errors.New("codex Desktop IPC connection closed")
	}
	readErr := c.readErr
	c.stateMu.Unlock()
	c.closeOnce.Do(func() { close(c.done) })
	c.waitersMu.Lock()
	for _, byThread := range c.waiters {
		for waiter := range byThread {
			select {
			case waiter.ch <- codexDesktopIPCSnapshotResult{Err: readErr}:
			default:
			}
		}
	}
	c.waitersMu.Unlock()
}

func (c *codexDesktopIPCClient) connectionError() error {
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	if c.readErr != nil {
		return c.readErr
	}
	return errors.New("codex Desktop IPC connection closed")
}

func (c *codexDesktopIPCClient) findThreadOwner(ctx context.Context, threadID string) (string, error) {
	threadID = strings.TrimSpace(threadID)
	if threadID == "" {
		return "", errors.New("codex Desktop thread id is empty")
	}
	handledBy, err := c.request(ctx, "thread-owner-discovery", codexDesktopIPCOwnerDiscoveryVersion, map[string]any{
		"hostId":         "local",
		"conversationId": threadID,
	}, "", nil)
	if err != nil {
		return "", err
	}
	if handledBy == "" {
		return "", errors.New("codex Desktop owner discovery returned an empty client id")
	}
	return handledBy, nil
}

func (c *codexDesktopIPCClient) setFollowing(threadID, ownerID string, following bool) error {
	threadID = strings.TrimSpace(threadID)
	ownerID = strings.TrimSpace(ownerID)
	if threadID == "" || ownerID == "" {
		return errors.New("codex Desktop following requires thread and owner ids")
	}
	return c.writeMessage(map[string]any{
		"type":            "broadcast",
		"method":          "thread-stream-following-changed",
		"sourceClientId":  c.clientID,
		"targetClientIds": []string{ownerID},
		"params": map[string]any{
			"conversationId": threadID,
			"hostId":         "local",
			"following":      following,
		},
		"version": codexDesktopIPCFollowingChangedVersion,
	})
}

func (c *codexDesktopIPCClient) snapshot(ctx context.Context, threadID, ownerID string) (codexDesktopIPCSnapshot, error) {
	waiter := &codexDesktopIPCSnapshotWaiter{
		ownerID: strings.TrimSpace(ownerID),
		ch:      make(chan codexDesktopIPCSnapshotResult, 1),
	}
	threadID = strings.TrimSpace(threadID)
	c.waitersMu.Lock()
	if c.waiters[threadID] == nil {
		c.waiters[threadID] = make(map[*codexDesktopIPCSnapshotWaiter]struct{})
	}
	c.waiters[threadID][waiter] = struct{}{}
	c.waitersMu.Unlock()
	defer func() {
		c.waitersMu.Lock()
		delete(c.waiters[threadID], waiter)
		if len(c.waiters[threadID]) == 0 {
			delete(c.waiters, threadID)
		}
		c.waitersMu.Unlock()
	}()
	if err := c.setFollowing(threadID, ownerID, true); err != nil {
		return codexDesktopIPCSnapshot{}, err
	}
	select {
	case result := <-waiter.ch:
		return result.Snapshot, result.Err
	case <-ctx.Done():
		return codexDesktopIPCSnapshot{}, ctx.Err()
	case <-c.done:
		return codexDesktopIPCSnapshot{}, c.connectionError()
	}
}

func (c *codexDesktopIPCClient) startTurn(ctx context.Context, threadID, ownerID, prompt string) (string, error) {
	var result struct {
		Result struct {
			Turn struct {
				ID string `json:"id"`
			} `json:"turn"`
		} `json:"result"`
	}
	_, err := c.request(ctx, "thread-follower-start-turn", codexDesktopIPCStartTurnVersion, map[string]any{
		"conversationId": threadID,
		"turnStart": map[string]any{
			"request": map[string]any{
				"threadId":    threadID,
				"turnTrigger": "cc-stand",
				"input": []any{map[string]any{
					"type":          "text",
					"text":          prompt,
					"text_elements": []any{},
				}},
			},
			"context": map[string]any{
				"inheritThreadSettings": true,
			},
		},
	}, ownerID, &result)
	if err != nil {
		return "", err
	}
	turnID := strings.TrimSpace(result.Result.Turn.ID)
	if turnID == "" {
		return "", errors.New("codex Desktop start turn returned an empty turn id")
	}
	return turnID, nil
}

func (c *codexDesktopIPCClient) Close() error {
	if c == nil {
		return nil
	}
	err := c.conn.Close()
	c.closeOnce.Do(func() { close(c.done) })
	return err
}

type codexDesktopRuntimeStatus struct {
	Type        string   `json:"type"`
	ActiveFlags []string `json:"activeFlags"`
}

type codexDesktopConversationSummary struct {
	ID                  string                    `json:"id"`
	Title               string                    `json:"title"`
	CWD                 string                    `json:"cwd"`
	UpdatedAt           int64                     `json:"updatedAt"`
	RecencyAt           int64                     `json:"recencyAt"`
	ResumeState         string                    `json:"resumeState"`
	ThreadRuntimeStatus codexDesktopRuntimeStatus `json:"threadRuntimeStatus"`
}

func decodeCodexDesktopConversationSummary(snapshot codexDesktopIPCSnapshot) (codexDesktopConversationSummary, error) {
	var summary codexDesktopConversationSummary
	if err := json.Unmarshal(snapshot.State, &summary); err != nil {
		return summary, fmt.Errorf("decode conversation snapshot: %w", err)
	}
	return summary, nil
}

func codexDesktopStatus(runtimeStatus string) (status string, resumable bool) {
	switch strings.TrimSpace(runtimeStatus) {
	case "active":
		return agentruntime.AgentSessionStatusRunning, false
	case "idle":
		return agentruntime.AgentSessionStatusIdle, true
	case "failed", "systemError":
		return agentruntime.AgentSessionStatusFailed, false
	default:
		return agentruntime.AgentSessionStatusUnknown, false
	}
}

func listCodexDesktopSessions(ctx context.Context, workDir, codexHome string, base []agentruntime.AgentSessionInfo) ([]agentruntime.AgentSessionInfo, error) {
	return listCodexDesktopSessionsAtPath(ctx, workDir, codexDesktopIPCPath(codexHome), base)
}

func listCodexDesktopSessionsAtPath(ctx context.Context, workDir, socketPath string, base []agentruntime.AgentSessionInfo) ([]agentruntime.AgentSessionInfo, error) {
	client, err := dialCodexDesktopIPC(ctx, socketPath)
	if err != nil {
		return nil, err
	}
	defer client.Close()
	wantCWD := canonicalCodexCWD(workDir)
	type probeResult struct {
		info agentruntime.AgentSessionInfo
		ok   bool
	}
	results := make(chan probeResult, len(base))
	var wg sync.WaitGroup
	semaphore := make(chan struct{}, 8)
	for _, provider := range base {
		provider := provider
		wg.Add(1)
		go func() {
			defer wg.Done()
			select {
			case semaphore <- struct{}{}:
				defer func() { <-semaphore }()
			case <-ctx.Done():
				return
			}
			probeCtx, cancelProbe := context.WithTimeout(ctx, 1500*time.Millisecond)
			ownerID, ownerErr := client.findThreadOwner(probeCtx, provider.ID)
			cancelProbe()
			if ownerErr != nil {
				return
			}
			defer func() { _ = client.setFollowing(provider.ID, ownerID, false) }()
			snapshotCtx, cancelSnapshot := context.WithTimeout(ctx, 2*time.Second)
			snapshot, snapshotErr := client.snapshot(snapshotCtx, provider.ID, ownerID)
			cancelSnapshot()
			if snapshotErr != nil {
				return
			}
			var state codexDesktopConversationState
			if json.Unmarshal(snapshot.State, &state) != nil || canonicalCodexCWD(state.CWD) != wantCWD {
				return
			}
			status, resumable := codexDesktopStatus(state.ThreadRuntimeStatus.Type)
			provider.CWD = wantCWD
			provider.Status = status
			provider.Resumable = resumable
			provider.Transport = codexDesktopIPCTransport
			if title := strings.TrimSpace(state.Title); title != "" {
				provider.Title = title
			}
			if currentTask := state.latestUserPrompt(); currentTask != "" {
				provider.Summary = currentTask
			}
			results <- probeResult{info: provider, ok: true}
		}()
	}
	go func() {
		wg.Wait()
		close(results)
	}()
	overlays := make([]agentruntime.AgentSessionInfo, 0, len(base))
	for result := range results {
		if result.ok {
			overlays = append(overlays, result.info)
		}
	}
	sort.Slice(overlays, func(i, j int) bool {
		if !overlays[i].ModifiedAt.Equal(overlays[j].ModifiedAt) {
			return overlays[i].ModifiedAt.After(overlays[j].ModifiedAt)
		}
		return overlays[i].ID < overlays[j].ID
	})
	return overlays, nil
}

func mergeCodexDesktopSessions(base, desktop []agentruntime.AgentSessionInfo) []agentruntime.AgentSessionInfo {
	byID := make(map[string]agentruntime.AgentSessionInfo, len(base)+len(desktop))
	for _, session := range base {
		byID[session.ID] = session
	}
	for _, overlay := range desktop {
		if existing, ok := byID[overlay.ID]; ok {
			overlay.MessageCount = existing.MessageCount
			overlay.GitBranch = existing.GitBranch
			if strings.TrimSpace(overlay.Title) == "" {
				overlay.Title = existing.Title
			}
			if strings.TrimSpace(overlay.Summary) == "" {
				overlay.Summary = existing.Summary
			}
			if strings.TrimSpace(overlay.Source) == "" {
				overlay.Source = existing.Source
			}
		}
		byID[overlay.ID] = overlay
	}
	result := make([]agentruntime.AgentSessionInfo, 0, len(byID))
	for _, session := range byID {
		result = append(result, session)
	}
	sort.Slice(result, func(i, j int) bool {
		if !result[i].ModifiedAt.Equal(result[j].ModifiedAt) {
			return result[i].ModifiedAt.After(result[j].ModifiedAt)
		}
		return result[i].ID < result[j].ID
	})
	return result
}
