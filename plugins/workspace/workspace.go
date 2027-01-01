// Package workspace 是官方工作区插件：纯页面内置插件，无额外权限、触发器或动作。
package workspace

import (
	_ "embed"

	pluginruntime "github.com/alibaba/cc-stand/plugins/runtime"
)

//go:embed plugin.yaml
var manifest []byte

//go:embed RECIPE.md
var recipe string

func init() {
	pluginruntime.MustRegister(pluginruntime.Definition{
		Manifest: manifest,
		Recipe:   recipe,
		Order:    30,
	})
}
