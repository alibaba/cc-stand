package a2a

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Client is a minimal A2A client. It talks JSON-RPC 2.0 to an agent's endpoint
// and can fetch the agent card for discovery.
type Client struct {
	// endpoint is the JSON-RPC URL (the agent card's "url" field).
	endpoint string
	bearer   string
	http     *http.Client
}

// NewClient builds a client targeting the given JSON-RPC endpoint. bearer is
// optional (sent as "Authorization: Bearer <bearer>" when non-empty).
func NewClient(endpoint, bearer string) *Client {
	return &Client{
		endpoint: strings.TrimRight(endpoint, "/"),
		bearer:   bearer,
		http:     &http.Client{Timeout: 15 * time.Minute},
	}
}

func (c *Client) auth(req *http.Request) {
	if c.bearer != "" {
		req.Header.Set("Authorization", "Bearer "+c.bearer)
	}
}

// GetAgentCard fetches and decodes the agent card from the given URL.
func (c *Client) GetAgentCard(ctx context.Context, cardURL string) (*AgentCard, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, cardURL, nil)
	if err != nil {
		return nil, err
	}
	c.auth(req)
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		return nil, fmt.Errorf("agent card: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	var card AgentCard
	if err := json.NewDecoder(resp.Body).Decode(&card); err != nil {
		return nil, fmt.Errorf("agent card decode: %w", err)
	}
	return &card, nil
}

// SendMessage sends a text message via `message/send` and returns the agent's
// reply text. It blocks until the task completes (or fails).
func (c *Client) SendMessage(ctx context.Context, text string) (string, error) {
	params := MessageSendParams{
		Message: Message{
			Kind:      "message",
			Role:      "user",
			Parts:     []Part{TextPart(text)},
			MessageID: newID("msg"),
		},
	}
	rawParams, _ := json.Marshal(params)
	reqEnvelope := RPCRequest{
		JSONRPC: "2.0",
		ID:      json.RawMessage(`"1"`),
		Method:  "message/send",
		Params:  rawParams,
	}
	body, _ := json.Marshal(reqEnvelope)

	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	c.auth(httpReq)

	resp, err := c.http.Do(httpReq)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("message/send: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(data)))
	}

	var rpcResp RPCResponse
	if err := json.Unmarshal(data, &rpcResp); err != nil {
		return "", fmt.Errorf("decode response: %w", err)
	}
	if rpcResp.Error != nil {
		return "", fmt.Errorf("a2a error %d: %s", rpcResp.Error.Code, rpcResp.Error.Message)
	}

	// Result may be a Task or a bare Message. Try Task first.
	var task Task
	if err := json.Unmarshal(rpcResp.Result, &task); err == nil && task.Kind == "task" {
		if task.Status.State == StateFailed {
			return "", fmt.Errorf("task failed: %s", task.Text())
		}
		return task.Text(), nil
	}
	var msg Message
	if err := json.Unmarshal(rpcResp.Result, &msg); err == nil && len(msg.Parts) > 0 {
		return msg.Text(), nil
	}
	return "", fmt.Errorf("unexpected result shape: %s", strings.TrimSpace(string(rpcResp.Result)))
}
