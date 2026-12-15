package bridge

import (
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
)

type platformPromptContext struct {
	Name                                                           string
	DWS                                                            bool
	Reactions, Tasks, Recall, Resources, ResourceSearch, Directory bool
	platformapi.DeliveryFeatures
}

func legacyDWSPlatformPrompt() platformPromptContext {
	return platformPromptContext{Name: "钉钉", DWS: true, Reactions: true, Tasks: true, Recall: true, Resources: true, ResourceSearch: true, Directory: true, DeliveryFeatures: platformapi.DeliveryFeatures{Quotes: true, Mentions: true, Attachments: true}}
}
func (e *Engine) platformPromptFor(sub dingconfig.SubscriptionConfig) platformPromptContext {
	result := platformPromptContext{Name: sub.Platform}
	transport := e.platformFor(sub.Platform)
	if transport == nil {
		return result
	}
	result.DWS = e.dwsAdapterFor(sub.Platform) != nil
	if result.DWS {
		result.Name = "钉钉"
	}
	if provider, ok := transport.(platformapi.DeliveryFeatureProvider); ok {
		result.DeliveryFeatures = provider.DeliveryFeatures()
	}
	_, result.Reactions = transport.(platformapi.Reactor)
	_, result.Tasks = transport.(platformapi.Tasks)
	_, result.Recall = transport.(platformapi.Recaller)
	_, result.Resources = transport.(platformapi.Resources)
	_, result.ResourceSearch = transport.(platformapi.ResourceSearch)
	_, result.Directory = transport.(platformapi.Directory)
	return result
}
func (p platformPromptContext) actions() string {
	actions := []string{"reply"}
	if p.Reactions {
		actions = append(actions, "react/react_text/unreact")
	}
	if p.Tasks {
		actions = append(actions, "todo_create/todo_update/todo_done")
	}
	if p.Recall {
		actions = append(actions, "recall")
	}
	if p.Attachments {
		actions = append(actions, "attachment")
	}
	return strings.Join(actions, ", ")
}
