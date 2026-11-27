// Package a2a implements a minimal, spec-aligned subset of the Agent2Agent
// (A2A) protocol — enough to expose a local agent (e.g. loopat) as an A2A
// server and to call any A2A-compliant agent as a client.
//
// Reference: https://a2a-protocol.org (JSON-RPC 2.0 over HTTP, agent cards).
// We implement the synchronous `message/send` path and agent-card discovery;
// streaming (`message/stream`) is intentionally out of scope for now.
package a2a

import "encoding/json"

// ProtocolVersion is the A2A spec version this implementation targets.
const ProtocolVersion = "0.2.5"

// Well-known relative path where an agent card is published.
const AgentCardPath = "/.well-known/agent-card.json"

// ── Agent Card ───────────────────────────────────────────────

// AgentCard is the discovery document describing an A2A agent.
type AgentCard struct {
	Name               string       `json:"name"`
	Description        string       `json:"description"`
	URL                string       `json:"url"`
	Version            string       `json:"version"`
	ProtocolVersion    string       `json:"protocolVersion"`
	Capabilities       Capabilities `json:"capabilities"`
	DefaultInputModes  []string     `json:"defaultInputModes"`
	DefaultOutputModes []string     `json:"defaultOutputModes"`
	Skills             []Skill      `json:"skills"`
}

// Capabilities advertises optional A2A features the agent supports.
type Capabilities struct {
	Streaming         bool `json:"streaming"`
	PushNotifications bool `json:"pushNotifications"`
}

// Skill describes a discrete capability the agent offers.
type Skill struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description string   `json:"description"`
	Tags        []string `json:"tags,omitempty"`
	Examples    []string `json:"examples,omitempty"`
}

// ── Messages, Parts, Tasks ───────────────────────────────────

// Part is a single piece of message content. Only text parts are supported.
type Part struct {
	Kind string `json:"kind"` // "text"
	Text string `json:"text,omitempty"`
}

// TextPart builds a text Part.
func TextPart(text string) Part { return Part{Kind: "text", Text: text} }

// Message is a single turn exchanged between client and agent.
type Message struct {
	Kind      string `json:"kind,omitempty"` // "message"
	Role      string `json:"role"`           // "user" | "agent"
	Parts     []Part `json:"parts"`
	MessageID string `json:"messageId,omitempty"`
	TaskID    string `json:"taskId,omitempty"`
	ContextID string `json:"contextId,omitempty"`
}

// Text concatenates all text parts of the message.
func (m Message) Text() string {
	var s string
	for _, p := range m.Parts {
		if p.Kind == "text" {
			s += p.Text
		}
	}
	return s
}

// Task states per the A2A spec.
const (
	StateSubmitted     = "submitted"
	StateWorking       = "working"
	StateInputRequired = "input-required"
	StateCompleted     = "completed"
	StateFailed        = "failed"
	StateCanceled      = "canceled"
)

// TaskStatus is the lifecycle state of a Task.
type TaskStatus struct {
	State     string   `json:"state"`
	Message   *Message `json:"message,omitempty"`
	Timestamp string   `json:"timestamp,omitempty"`
}

// Artifact is an output produced by the agent for a task.
type Artifact struct {
	ArtifactID string `json:"artifactId"`
	Name       string `json:"name,omitempty"`
	Parts      []Part `json:"parts"`
}

// Task is the unit of work tracked by an A2A agent.
type Task struct {
	Kind      string     `json:"kind"` // "task"
	ID        string     `json:"id"`
	ContextID string     `json:"contextId"`
	Status    TaskStatus `json:"status"`
	Artifacts []Artifact `json:"artifacts,omitempty"`
	History   []Message  `json:"history,omitempty"`
}

// Text returns the concatenated text of all artifact parts, falling back to
// the status message text when there are no artifacts.
func (t Task) Text() string {
	var s string
	for _, a := range t.Artifacts {
		for _, p := range a.Parts {
			if p.Kind == "text" {
				s += p.Text
			}
		}
	}
	if s == "" && t.Status.Message != nil {
		s = t.Status.Message.Text()
	}
	return s
}

// MessageSendParams are the params for the `message/send` method.
type MessageSendParams struct {
	Message       Message         `json:"message"`
	Configuration json.RawMessage `json:"configuration,omitempty"`
	Metadata      json.RawMessage `json:"metadata,omitempty"`
}

// ── JSON-RPC 2.0 envelopes ───────────────────────────────────

// RPCRequest is a JSON-RPC 2.0 request.
type RPCRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

// RPCResponse is a JSON-RPC 2.0 response.
type RPCResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

// RPCError is a JSON-RPC 2.0 error object.
type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Data    any    `json:"data,omitempty"`
}

func (e *RPCError) Error() string { return e.Message }

// Standard + A2A-specific JSON-RPC error codes.
const (
	ErrParse          = -32700
	ErrInvalidRequest = -32600
	ErrMethodNotFound = -32601
	ErrInvalidParams  = -32602
	ErrInternal       = -32603
)
