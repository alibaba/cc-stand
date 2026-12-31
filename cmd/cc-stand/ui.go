package main

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const uiUsage = `用法：cc-stand ui <操作> [参数]
  catalog                           查看组件、绑定和示例
  list                              查询当前对话的所有界面
  get --instance-id <实例>           读取指定界面的当前状态
  emit --stdin                       发布一张卡片的 JSON、JSONL 或 JSON 数组，逐条返回回执
  share --instance-id <实例>         本人查看来客预览、版本、公开路径和已有邀请
  share --instance-id <实例> --version 1 --public-paths '["/days"]'
                                     本人按预览确认分享，无公开字段时传 '[]'
  unshare --instance-id <实例>       本人撤销邀请
  action --stdin                     本人提交一次操作，输入含 instance_id、version、operation_id 和 message 的 JSON，交卷时另带 data_model

Stand 仅使用当前轮次。本人 list 和创建卡片时指定 --stand-id <id> 或 --subscription-id <id>。
创建时用 --summary <说明>，更新或删除时用 --instance-id <实例> --version <当前版本>。
一次性表单须在创建时指定 --submit-actions submit,decline 并设置 sendDataModel 为 true。
用 --operation-id <唯一键> 标记一次发布，重试时沿用此键及原输入。未指定时自动生成。`

const uiCatalog = `A2UI 1.0，catalogId: cc-stand。
组件：Text、Column、Row、List、Card、Divider、Tabs、Button、TextField、CheckBox、ChoicePicker、Slider、DateTimeInput、Progress。
可用 @path 绑定数据，@call 调用渲染器声明的函数。表单通过 action.event 回传值。
内嵌 HTML 用 McpApp，@catalogId 见下例。htmlContent 传完整文档字符串，支持样式、脚本和 Canvas。沙箱无本机工具、Cookie 或浏览器存储。优先自包含，不能放密钥。
{"version":"1.0","createSurface":{"surfaceId":"score","catalogId":"cc-stand","components":[{"id":"root","component":"McpApp","@catalogId":"https://a2ui.org/specification/v1_0/catalogs/mcp/catalog.json","title":"Score","htmlContent":"<!doctype html><meta charset=utf-8><style>button{font:24px system-ui;padding:12px 24px}</style><button>+1</button> <output>0</output><script>const out=document.querySelector('output');document.querySelector('button').onclick=()=>out.value=Number(out.value)+1</script>"}]}}
可用 data.paths 将应用键映射到输入字段（如 {"day":"/day"}），走 MCP Apps 握手和数据通知，简单回传用卡片的原生提交按钮。需要外部服务时，csp.connectDomains 和 resourceDomains 只能指定同一 HTTP(S) 来源，运行前由本人确认，仅本机可用。
一次性表单（ui emit --summary '填写称呼' --submit-actions submit --stdin）：
{"version":"1.0","createSurface":{"surfaceId":"signup","catalogId":"cc-stand","sendDataModel":true,"components":[{"id":"root","component":"Column","children":["name","go"]},{"id":"name","component":"TextField","label":"怎么称呼你？","value":{"@path":"/name"}},{"id":"go","component":"Button","child":"label","action":{"event":{"name":"submit"}}},{"id":"label","component":"Text","text":"提交"}],"dataModel":{"name":""}}}
只有声明的动作会结束填写。提交后可回看交卷时的内容。表单值不代表外发授权。
示例（按行交给 ui emit --summary '选择日期' --stdin）：
{"version":"1.0","createSurface":{"surfaceId":"plan","catalogId":"cc-stand","components":[{"id":"root","component":"Column","children":["title","go"]},{"id":"title","component":"Text","text":{"@path":"/date"}},{"id":"go","component":"Button","child":"label","action":{"event":{"name":"choose","context":{"date":{"@path":"/date"}}}}},{"id":"label","component":"Text","text":"确认日期"}],"dataModel":{"date":"周五"}}}
{"version":"1.0","updateDataModel":{"surfaceId":"plan","path":"/date","value":"周六"}}
{"version":"1.0","updateComponents":{"surfaceId":"plan","components":[{"id":"label","component":"Text","text":"确定周六"}]}}
关闭：{"version":"1.0","deleteSurface":{"surfaceId":"plan"}}
函数消息用 --instance-id 和 --version 指定界面及版本，回复时沿用 functionCallId：
{"version":"1.0","callRendererFunction":{"functionCallId":"f1","surfaceId":"plan","callFunction":{"@call":"viewportWidth","catalogId":"cc-stand","args":{}}}}
{"version":"1.0","agentFunctionResponse":{"functionCallId":"f2","value":"已查到"}}`

func runUI(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 || cliHelpToken(args[0]) {
		_, err := fmt.Fprintln(out, uiUsage)
		return err
	}
	op := args[0]
	if op == "catalog" && len(args) == 1 {
		_, err := fmt.Fprintln(out, uiCatalog)
		return err
	}
	fs := flag.NewFlagSet("ui "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	fs.Usage = func() { _, _ = fmt.Fprintln(out, uiUsage) }
	config := fs.String("config", dingconfig.DefaultPath(), "配置文件")
	var req bridge.UIEmitRequest
	if op == "list" || op == "emit" {
		fs.StringVar(&req.StandID, "stand-id", "", "目标 Stand")
		fs.StringVar(&req.SubscriptionID, "subscription-id", "", "目标订阅")
	}
	share := op == "share" || op == "unshare"
	if op == "get" || op == "emit" || share {
		fs.StringVar(&req.InstanceID, "instance-id", "", "界面实例")
	}
	var stdin bool
	var paths string
	switch op {
	case "emit":
		fs.StringVar(&req.Summary, "summary", "", "界面的文字说明")
		fs.Func("submit-actions", "结束填写的动作名，用逗号分隔", func(value string) error {
			for name := range strings.SplitSeq(value, ",") {
				req.SubmitActions = append(req.SubmitActions, strings.TrimSpace(name))
			}
			return nil
		})
		fs.StringVar(&req.OperationID, "operation-id", "", "重试标识")
		fs.IntVar(&req.Version, "version", 0, "预期版本")
		fs.BoolVar(&stdin, "stdin", false, "从标准输入读取消息")
	case "action":
		fs.BoolVar(&stdin, "stdin", false, "从标准输入读取操作")
	case "share":
		fs.IntVar(&req.Version, "version", 0, "预览版本")
		fs.StringVar(&paths, "public-paths", "", "预览中的公开路径 JSON 数组")
	case "get", "list", "unshare":
	default:
		return errors.New(uiUsage)
	}
	if err := fs.Parse(args[1:]); errors.Is(err, flag.ErrHelp) {
		return nil
	} else if err != nil {
		return err
	}
	if fs.NArg() != 0 || (op == "get" || share) && req.InstanceID == "" || (op == "emit" || op == "action") && !stdin {
		return errors.New(uiUsage)
	}
	if os.Getenv(bridge.ExecIDEnv) != "" {
		return errors.New("Execution 不能操作控制台界面，请交还 Proxy")
	}
	turn := hasImplicitProxyContext() || currentTurnCapability() != ""
	target := req.StandID != "" || req.SubscriptionID != ""
	if turn && (op == "action" || share || target) {
		return errors.New("轮次只能读取或发布当前对话的界面")
	}
	needsTarget := op == "list" || op == "emit" && req.InstanceID == ""
	if !turn && needsTarget && (req.StandID == "") == (req.SubscriptionID == "") {
		return errors.New("请指定 --stand-id 或 --subscription-id 其中之一")
	}
	if op == "emit" && (req.InstanceID != "" || req.Version != 0) && (target || req.InstanceID == "" || req.Version < 1) {
		return errors.New("更新或删除请只用 --instance-id 和 --version 定位界面")
	}
	if hasImplicitProxyContext() && currentTurnCapability() == "" {
		if _, err := resolveImplicitProxyTurn(*config); err != nil {
			return sanitizeTurnContextError(err)
		}
	}
	enc := json.NewEncoder(out)
	var data json.RawMessage
	switch op {
	case "share", "unshare":
		method := http.MethodGet
		var body any
		if op == "unshare" {
			method = http.MethodDelete
		} else if req.Version != 0 || paths != "" {
			var confirmed []string
			if req.Version < 1 || json.Unmarshal([]byte(paths), &confirmed) != nil || confirmed == nil {
				return errors.New("请按预览提供 --version 和 --public-paths JSON 数组")
			}
			method = http.MethodPost
			body = map[string]any{"version": req.Version, "public_paths": confirmed}
		}
		if err := apiRequest(*config, method, "/api/ui/share?instance_id="+url.QueryEscape(req.InstanceID), body, &data); err != nil {
			return err
		}
		return enc.Encode(data)
	case "list", "get":
		query := url.Values{}
		for key, value := range map[string]string{"instance_id": req.InstanceID, "stand_id": req.StandID, "subscription_id": req.SubscriptionID} {
			if value != "" {
				query.Set(key, value)
			}
		}
		if err := apiGet(*config, "/api/ui/surfaces?"+query.Encode(), &data); err != nil {
			return err
		}
		return enc.Encode(data)
	case "action":
		var action bridge.UIActionRequest
		dec := json.NewDecoder(in)
		if err := dec.Decode(&action); err != nil {
			return err
		}
		if dec.Decode(new(json.RawMessage)) != io.EOF {
			return errors.New("请只提交一次操作")
		}
		if err := apiPost(*config, "/api/ui/action", action, &data); err != nil {
			return err
		}
		return enc.Encode(data)
	}
	return emitUI(*config, req, in, enc)
}

func emitUI(config string, req bridge.UIEmitRequest, in io.Reader, enc *json.Encoder) error {
	dec := json.NewDecoder(in)
	count := 0
	base := strings.TrimSpace(req.OperationID)
	if base == "" {
		base = rand.Text()
	}
	for {
		var raw json.RawMessage
		err := dec.Decode(&raw)
		if errors.Is(err, io.EOF) && count > 0 {
			return nil
		}
		if err != nil {
			return fmt.Errorf("第 %d 条界面消息无效：%w", count+1, err)
		}
		messages := []json.RawMessage{raw}
		if bytes.HasPrefix(raw, []byte("[")) {
			if err := json.Unmarshal(raw, &messages); err != nil {
				return err
			}
		}
		for _, message := range messages {
			count++
			req.Message = message
			req.OperationID = fmt.Sprintf("%s/%d", base, count)
			var data json.RawMessage
			if err := apiPost(config, "/api/ui/emit", req, &data); err != nil {
				return fmt.Errorf("第 %d 条消息失败，已提交 %d 条：%w", count, count-1, err)
			}
			if err := enc.Encode(data); err != nil {
				return err
			}
			// 后续增量绑定上一条回执，避免同名卡片重建后误改新实例。
			var receipt struct {
				InstanceID string `json:"instance_id"`
				Version    int    `json:"version"`
			}
			if err := json.Unmarshal(data, &receipt); err != nil {
				return err
			}
			req.InstanceID, req.Version = receipt.InstanceID, receipt.Version
			req.StandID, req.SubscriptionID, req.SubmitActions = "", "", nil
		}
	}
}
