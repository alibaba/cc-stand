package a2a

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"time"
)

// Executor runs one A2A task. Given the user's input text (and a context for
// cancellation), it returns the agent's textual reply. Implementations bridge
// to a concrete backend (e.g. loopat).
type Executor interface {
	Execute(ctx context.Context, userText string) (string, error)
}

// Server exposes an Executor as an A2A agent over HTTP: an agent card for
// discovery plus a JSON-RPC endpoint handling `message/send`.
type Server struct {
	card     AgentCard
	executor Executor
}

// NewServer builds an A2A server. The card's URL should point at the JSON-RPC
// endpoint where this server is mounted.
func NewServer(card AgentCard, executor Executor) *Server {
	if card.ProtocolVersion == "" {
		card.ProtocolVersion = ProtocolVersion
	}
	if len(card.DefaultInputModes) == 0 {
		card.DefaultInputModes = []string{"text/plain"}
	}
	if len(card.DefaultOutputModes) == 0 {
		card.DefaultOutputModes = []string{"text/plain"}
	}
	return &Server{card: card, executor: executor}
}

// Card returns the (normalized) agent card.
func (s *Server) Card() AgentCard { return s.card }

// HandleAgentCard serves the agent card (GET).
func (s *Server) HandleAgentCard(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	writeJSON(w, http.StatusOK, s.card)
}

// HandleRPC serves the JSON-RPC endpoint (POST). Supports `message/send`.
func (s *Server) HandleRPC(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	var req RPCRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeRPC(w, nil, nil, &RPCError{Code: ErrParse, Message: "parse error: " + err.Error()})
		return
	}
	if req.JSONRPC != "2.0" || req.Method == "" {
		writeRPC(w, req.ID, nil, &RPCError{Code: ErrInvalidRequest, Message: "invalid JSON-RPC request"})
		return
	}

	switch req.Method {
	case "message/send":
		s.handleMessageSend(r.Context(), w, req)
	default:
		writeRPC(w, req.ID, nil, &RPCError{Code: ErrMethodNotFound, Message: "method not found: " + req.Method})
	}
}

func (s *Server) handleMessageSend(ctx context.Context, w http.ResponseWriter, req RPCRequest) {
	var params MessageSendParams
	if err := json.Unmarshal(req.Params, &params); err != nil {
		writeRPC(w, req.ID, nil, &RPCError{Code: ErrInvalidParams, Message: "invalid params: " + err.Error()})
		return
	}
	userText := params.Message.Text()
	if userText == "" {
		writeRPC(w, req.ID, nil, &RPCError{Code: ErrInvalidParams, Message: "message has no text part"})
		return
	}

	contextID := params.Message.ContextID
	if contextID == "" {
		contextID = newID("ctx")
	}
	taskID := newID("task")

	reply, err := s.executor.Execute(ctx, userText)
	if err != nil {
		// Surface execution failure as a failed Task (not an RPC error) so the
		// client still gets a structured result it can inspect.
		task := Task{
			Kind:      "task",
			ID:        taskID,
			ContextID: contextID,
			Status: TaskStatus{
				State:     StateFailed,
				Message:   agentMessage(taskID, contextID, err.Error()),
				Timestamp: nowRFC3339(ctx),
			},
		}
		writeRPCResult(w, req.ID, task)
		return
	}

	task := Task{
		Kind:      "task",
		ID:        taskID,
		ContextID: contextID,
		Status: TaskStatus{
			State:     StateCompleted,
			Timestamp: nowRFC3339(ctx),
		},
		Artifacts: []Artifact{{
			ArtifactID: newID("artifact"),
			Name:       "response",
			Parts:      []Part{TextPart(reply)},
		}},
		History: []Message{params.Message},
	}
	writeRPCResult(w, req.ID, task)
}

func agentMessage(taskID, contextID, text string) *Message {
	return &Message{
		Kind:      "message",
		Role:      "agent",
		Parts:     []Part{TextPart(text)},
		MessageID: newID("msg"),
		TaskID:    taskID,
		ContextID: contextID,
	}
}

func writeRPCResult(w http.ResponseWriter, id json.RawMessage, result any) {
	raw, err := json.Marshal(result)
	if err != nil {
		writeRPC(w, id, nil, &RPCError{Code: ErrInternal, Message: "marshal result: " + err.Error()})
		return
	}
	writeRPC(w, id, raw, nil)
}

func writeRPC(w http.ResponseWriter, id json.RawMessage, result json.RawMessage, rpcErr *RPCError) {
	resp := RPCResponse{JSONRPC: "2.0", ID: id, Result: result, Error: rpcErr}
	writeJSON(w, http.StatusOK, resp)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// newID returns a short unique id with the given prefix.
func newID(prefix string) string {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return prefix + "_" + hex.EncodeToString(b[:])
}

// nowRFC3339 returns the current time as RFC3339, or "" if the context carries
// no deadline clock. time.Now is fine in normal server runtime.
func nowRFC3339(_ context.Context) string {
	return time.Now().UTC().Format(time.RFC3339)
}
