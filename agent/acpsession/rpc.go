package acpsession

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/alibaba/cc-stand/agent/runtime"
	acp "github.com/coder/acp-go-sdk"
)

// PublicModelDiscoveryError allows only diagnostics whose fields are known to
// exclude provider messages, credentials, private paths, and raw payloads.
func PublicModelDiscoveryError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var requestErr *RequestError
	if errors.As(err, &requestErr) {
		return requestErr
	}
	if errors.Is(err, ErrModelCatalogUnavailable) {
		return ErrModelCatalogUnavailable
	}
	var startupErr *agentruntime.OwnedProcessStartError
	if errors.As(err, &startupErr) {
		return startupErr
	}
	return errors.New("acp: model discovery failed; check agent configuration and diagnostics")
}

// Provider RequestError messages/data may echo credentials and private tool
// payloads. Keep the protocol code and local operation, never the raw payload.
func publicError(err error) error {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	var rpcErr *acp.RequestError
	if errors.As(err, &rpcErr) {
		return safeRequestError("", err, nil, nil)
	}
	return err
}

// Use the SDK connection directly: current Hermes/OpenCode still implement
// session/set_model, which the SDK's generated ClientSideConnection no longer
// exposes. Framing, concurrent requests and errors remain owned by the SDK.
func (c *client) handleRequest(ctx context.Context, method string, data json.RawMessage) (any, *acp.RequestError) {
	switch method {
	case "session/update":
		return dispatch(ctx, data, func(ctx context.Context, p acp.SessionNotification) (struct{}, error) {
			return struct{}{}, c.SessionUpdate(ctx, p)
		})
	case "session/request_permission":
		return dispatch(ctx, data, c.RequestPermission)
	case "fs/read_text_file":
		return dispatch(ctx, data, c.ReadTextFile)
	case "fs/write_text_file":
		return dispatch(ctx, data, c.WriteTextFile)
	case "terminal/create":
		return dispatch(ctx, data, c.CreateTerminal)
	case "terminal/output":
		return dispatch(ctx, data, c.TerminalOutput)
	case "terminal/wait_for_exit":
		return dispatch(ctx, data, c.WaitForTerminalExit)
	case "terminal/kill":
		return dispatch(ctx, data, c.KillTerminal)
	case "terminal/release":
		return dispatch(ctx, data, c.ReleaseTerminal)
	default:
		return nil, acp.NewMethodNotFound(method)
	}
}

func dispatch[P, R any](ctx context.Context, data json.RawMessage, fn func(context.Context, P) (R, error)) (any, *acp.RequestError) {
	var params P
	if err := json.Unmarshal(data, &params); err != nil {
		return nil, acp.NewInvalidParams(map[string]any{"error": "invalid request parameters"})
	}
	response, err := fn(ctx, params)
	if err != nil {
		var rpcErr *acp.RequestError
		if errors.As(err, &rpcErr) {
			return nil, rpcErr
		}
		return nil, acp.NewInternalError(map[string]any{"error": err.Error()})
	}
	return response, nil
}
