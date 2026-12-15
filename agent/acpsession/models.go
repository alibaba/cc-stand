package acpsession

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	acp "github.com/coder/acp-go-sdk"

	"github.com/alibaba/cc-stand/agent/runtime"
)

const modelProbeTimeout = 2 * time.Minute

var ErrModelCatalogUnavailable = errors.New("acp: agent did not advertise a model config option")

// ListModelOptions probes the model catalog the agent advertises in session/new
// configOptions. That catalog is authoritative for session/set_model: ids that
// only appear in a CLI display list (e.g. `cursor-agent --list-models`) are
// rejected over ACP. The caller's Config decides the capability handshake, so
// agents that gate their catalog on a client capability still expose it here.
func ListModelOptions(ctx context.Context, cfg Config) ([]agentruntime.ModelOption, error) {
	ctx, cancel := context.WithTimeout(ctx, modelProbeTimeout)
	defer cancel()
	// A model catalog is workspace-independent, so probe in a private temp dir
	// instead of creating a throwaway session inside the caller's workspace,
	// where it would pollute session/list results.
	probeDir, err := os.MkdirTemp("", "cc-stand-acp-models-")
	if err != nil {
		return nil, fmt.Errorf("acp models: create probe dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(probeDir) }()
	cfg.WorkDir, err = CanonicalWorkDir(probeDir)
	if err != nil {
		return nil, fmt.Errorf("acp models: resolve cwd: %w", err)
	}
	client := newClient(ctx, cfg.WorkDir, "default", cfg.Env, nil)
	proc, err := startProcess(ctx, cfg, client)
	if err != nil {
		return nil, err
	}
	defer proc.Close()
	response, err := acp.SendRequest[acp.NewSessionResponse](proc.conn, ctx, "session/new", acp.NewSessionRequest{
		Cwd: cfg.WorkDir, McpServers: []acp.McpServer{}, Meta: cfg.SessionMeta,
	})
	if err != nil {
		return nil, fmt.Errorf("acp: session/new: %w", publicError(err))
	}
	var models []agentruntime.ModelOption
	if cfg.ModelConfigID != "" {
		selector, err := modelConfigSelector(response.ConfigOptions, cfg.ModelConfigID)
		if err != nil {
			return nil, fmt.Errorf("acp: %w", err)
		}
		entries := configSelectEntries(selector.Options)
		models = make([]agentruntime.ModelOption, 0, len(entries))
		for _, entry := range entries {
			// Config values are opaque IDs matched exactly during session setup.
			models = append(models, agentruntime.ModelOption{Name: string(entry.Value), Desc: strings.TrimSpace(entry.Name)})
		}
	} else {
		models = modelOptionsFromConfigOptions(response.ConfigOptions)
	}
	if len(models) == 0 {
		return nil, ErrModelCatalogUnavailable
	}
	return models, nil
}

func configSelectEntries(options acp.SessionConfigSelectOptions) []acp.SessionConfigSelectOption {
	var entries []acp.SessionConfigSelectOption
	if ungrouped := options.Ungrouped; ungrouped != nil {
		entries = append(entries, *ungrouped...)
	}
	if grouped := options.Grouped; grouped != nil {
		for _, group := range *grouped {
			entries = append(entries, group.Options...)
		}
	}
	return entries
}

func modelConfigSelector(options []acp.SessionConfigOption, id string) (*acp.SessionConfigOptionSelect, error) {
	var selector *acp.SessionConfigOptionSelect
	matches := 0
	for _, option := range options {
		if option.Select != nil && string(option.Select.Id) == id {
			matches++
			if option.Select.Type == "select" {
				selector = option.Select
			}
		}
		if option.Boolean != nil && string(option.Boolean.Id) == id {
			matches++
		}
	}
	if matches == 0 {
		return nil, errors.New("agent did not advertise the requested model config option")
	}
	if matches != 1 {
		return nil, errors.New("agent advertised ambiguous model config options")
	}
	if selector == nil {
		return nil, errors.New("agent model config option is not a select")
	}
	return selector, nil
}

func modelOptionsFromConfigOptions(options []acp.SessionConfigOption) []agentruntime.ModelOption {
	for _, option := range options {
		selector := option.Select
		if selector == nil || selector.Id != "model" {
			continue
		}
		entries := configSelectEntries(selector.Options)
		models := make([]agentruntime.ModelOption, 0, len(entries))
		for _, entry := range entries {
			value := strings.TrimSpace(string(entry.Value))
			if value == "" {
				continue
			}
			models = append(models, agentruntime.ModelOption{Name: value, Desc: strings.TrimSpace(entry.Name)})
		}
		return models
	}
	return nil
}
