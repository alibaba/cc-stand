package bridge

import (
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

const uiMCPCatalog = "https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json"

// 同一张卡片最多请求一个 HTTP(S) 来源。此值也用于客户端展示加载授权。
var uiMCPOrigin = regexp.MustCompile(`^https?://([a-zA-Z0-9.-]+|\[[a-fA-F0-9:]+\])(:[0-9]+)?$`)

func validUIMCPOrigin(s string) bool {
	if !uiMCPOrigin.MatchString(s) {
		return false
	}
	u, err := url.Parse(s)
	if err != nil || u.Hostname() == "" {
		return false
	}
	if port := u.Port(); port != "" {
		_, err = strconv.ParseUint(port, 10, 16)
	}
	return err == nil
}

func uiMCPCSP(value any, origin string) (string, error) {
	csp, ok := value.(uiObject)
	if !ok {
		return "", uiInvalid("McpApp 的 csp 必须是对象")
	}
	for kind, domains := range csp {
		list, ok := domains.([]any)
		if !ok || (kind != "connectDomains" && kind != "resourceDomains") || len(list) > 1 {
			return "", uiInvalid("McpApp 只允许一个连接和资源来源")
		}
		if len(list) == 0 {
			continue
		}
		source, _ := list[0].(string)
		if !validUIMCPOrigin(source) || origin != "" && origin != source {
			return "", uiInvalid("同一张卡片只允许一个不含路径的 HTTP(S) 来源")
		}
		origin = source
	}
	return origin, nil
}

func uiMCPApps(create uiObject) []uiObject {
	var apps []uiObject
	components, _ := create["components"].([]any)
	for _, item := range components {
		c, _ := item.(uiObject)
		if c["component"] == "McpApp" {
			apps = append(apps, c)
		}
	}
	return apps
}

// 本机和分享端使用同一份声明约束。HTML 必须是字面量，避免数据更新替换已获准运行的页面。
func validateUIMCP(create uiObject, p *uiProjection) error {
	var origin string
	for _, app := range uiMCPApps(create) {
		catalog, ok := app["@catalogId"]
		if !ok {
			catalog = create["catalogId"]
		}
		if catalog != uiMCPCatalog || strings.TrimSpace(uiString(app, "htmlContent")) == "" {
			return uiInvalid("McpApp 需要 MCP 组件目录和非空的 HTML 文档")
		}
		if p != nil && !p.visited[uiString(app, "id")] {
			return uiInvalid("分享前请移除未展示的 McpApp")
		}
		for name, v := range app {
			switch name {
			case "id", "component", "@catalogId", "htmlContent":
				continue
			case "title":
				if _, ok := v.(string); ok {
					continue
				}
			case "data":
				if !validUIMCPPaths(v, p) {
					return uiInvalid("McpApp 需要独立的非根绑定路径，分享时只能绑定可见的输入字段")
				}
				continue
			case "csp":
				var err error
				origin, err = uiMCPCSP(v, origin)
				if err != nil {
					return err
				}
				if p != nil && origin != "" {
					return uiInvalid("使用外部连接或资源的 McpApp 只能在本机打开")
				}
				continue
			case "allowedTools":
				if tools, ok := v.([]any); ok && len(tools) == 0 {
					continue
				}
			case "permissions", "allowedFunctions":
				if fields, ok := v.(uiObject); ok && len(fields) == 0 {
					continue
				}
			}
			return uiInvalid("不支持此 McpApp 属性或权限：" + name)
		}
	}
	return nil
}

func validUIMCPPaths(value any, p *uiProjection) bool {
	data, _ := value.(uiObject)
	paths, ok := data["paths"].(uiObject)
	if !ok || len(data) != 1 {
		return false
	}
	seen := map[string]bool{}
	for key, raw := range paths {
		path, _ := raw.(string)
		if key == "" || key == "toolInput" || key == "toolResult" || key == "modelContext" || !strings.HasPrefix(path, "/") || path == "/" || seen[path] {
			return false
		}
		seen[path] = true
		// 双向绑定只能复用公开题面中的可填控件。只读组件在投影时已展开为字面量。
		if p != nil && !slices.ContainsFunc(p.components, func(entry any) bool {
			c, _ := entry.(uiObject)
			return uiBindingPath(c["value"]) == path
		}) {
			return false
		}
	}
	return true
}
