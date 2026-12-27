package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/alibaba/cc-stand/bridge"
	"github.com/alibaba/cc-stand/dingconfig"
)

const timerUsage = `定时 CC · 仅限当前群聊或单聊中的 Proxy
用法：cc-stand timer <操作> [参数]
  create (--at <RFC3339> | --cron '<五字段>' | --interval-seconds <秒>) --stdin [--send off|approval|auto|always]
  create --script-language sh|bash|python3 --stdin [--summary <任务摘要>] [--interval-seconds <秒>] [--send off|approval|auto|always]
  list
  update --id <CC ID> [--at <RFC3339> | --cron '<五字段>' | --interval-seconds <秒>] [--stdin] [--send off|approval|auto|always]
  pause | resume | delete  --id <CC ID>

仅按本人在本轮的明确要求，管理当前对话中交给自己的定时 CC。先用 list 核对 ID。
独立任务用 timer，稍后继续当前这件事用 cc-stand continuation wake。
--at 只执行一次，写明日期、时间和时区偏移，如 2030-05-12T14:00:00+08:00。--cron 按服务端时区，依次为分、时、日、月、星期。
--interval-seconds 按固定间隔重复，填正整数秒，例如每隔 2 小时用 --interval-seconds 7200。改期和恢复沿用原创建时间计算，以下次执行时间为准。
时间或意图不明确时先确认。--stdin 读取完整任务，写清范围、要求和结果去向，不能依赖当前聊天上下文。
例如：echo '汇总本群当天进展，只向我汇报' | cc-stand timer create --cron '0 18 * * *' --stdin

临时监测一个明确的外部目标，默认命中一次即结束。本人明确要求持续监测时，在首行写清何时恢复原监听、何时结束。只提交脚本草稿，本人确认前不要运行。本人启用或恢复后立即查一次，之后默认每 60 秒检查，间隔可设 60 至 86400 秒。监测无总时限，单次检查限时 10 秒。
用带引号的 here-document 传入，避免生成时执行脚本。stdin 首行写完整交办（目标、成功和失败时分别要做什么、结果去向），从第二行开始写只读检查脚本，源码最多 32 KiB。
请用 --summary 写一句给本人看的摘要（最多 120 字），只说监听目标和命中后做什么，不写命令、凭据或执行步骤。摘要不代替首行完整交办。
cc-stand timer create --script-language sh --summary '流水线 812 结束时向我汇报结果' --stdin <<'CC_SCRIPT'
跟进流水线 812，成功汇报结果，失败说明原因。
<此处填写只读脚本>
CC_SCRIPT
在 daemon 的临时目录中单次查询后退出，不循环、不外发、不装包、不写入凭据。文件用绝对路径。使用 Python 标准库或本机非交互 CLI，调用 CLI 时勿读取脚本 stdin。
stdout 只输出一条 JSON，退出码为 0。必填 status，可选字段仅限 baseline、reason、message。仍在运行用 {"status":"waiting"}，业务成功或失败用 succeeded 或 failed。
仅 succeeded 和 failed 会把可选字符串 message 作为外部数据交给 Stand，其余状态忽略。摘要最多 256 个字符，超长截断。勿包含凭据、文件正文或原始响应。
必须处理查询失败。明确登录失效用 auth_required，其他检查错误用 blocked。断网、限流或服务暂不可用时输出 {"status":"blocked","reason":"unavailable"}，查询超时可用 reason=timeout。以上情况由调度器自动退避重试，不要在脚本里循环。其他错误用 missing_tool、permission_denied、not_found 或 unrecognized，停止检查等本人处理。
捕获 CLI 的退出码和输出，不能把未知结果当成等待。

持续监测文件、分支和新增事件时，必须读取环境变量 CC_STAND_BASELINE。由系统按本条 CC 保存进度，不另写进度文件。生成脚本时不要预读文件或写死哈希、inode。
基准为空时，首次成功查询返回 {"status":"waiting","baseline":"ab12cd34"}，用实际文件指纹、分支 SHA 或事件位置替换示例值。限 1 至 256 个英文字母、数字或 ._:-，不得含凭据或正文。
未变只返回 {"status":"waiting"}，不能用 waiting 改动已有基准。变化时返回 {"status":"succeeded","message":"发生变化","baseline":"ef56ab78"}。持续监测时必须带上本次处理到的新位置；多个事件要覆盖全部或逐条推进，不能跳过未处理项。分支变动可在 message 中带上起止 SHA。
succeeded 和 failed 的 baseline 在本次命中处理完并成功恢复后才生效，未提供则沿用原值。不要在恢复时重新取最新位置。

检查脚本只判断状态。每次业务命中（succeeded 或 failed）后，唤醒 Stand 按首行交办和当前权限执行。需要手动恢复的检查报错只提醒本人，不执行交办、不外发。
收到 script_status=pending 后只说已生成草稿并告知 id，请本人在右侧 CC 面板核对脚本、交办和发送策略，再确认启用。不要声称已启用。list 可核对脚本状态。启用、暂停、检查受阻后的手动恢复和删除均由本人在面板操作。
脚本业务命中轮次仅可用 timer resume --id <本条 CC ID> 恢复原监听，无需 list。交办明确要求持续监测时，新增内容处理到本次命中位置即可恢复；冲突、告警等状态需确认命中条件已解除。恢复后等一个检查间隔再查。收到本条 ID 和 script_status=watching 才能说已恢复。

脚本 CC 命中后的执行和发送权限与普通定时 CC 相同。新建默认只向本人汇报。仅本人明确要求外发时用 --send，权限不能超过当前 CC。指定策略会将动作范围设为仅回复，off 禁止全部对外动作。
approval 先审批，auto 允许自动发送，always 连草稿也直接发送。更新时不填的项保持原样。
只在收到成功回执后说已创建，并附 id 和带时区的 next_at。有 disabled_reason 时说明当前无法触发。
失败时说明原因，结果不明时先 list 核对，避免重复创建。`

func runTimerCommand(args []string, in io.Reader, out io.Writer) error {
	if len(args) == 0 {
		return errors.New(timerUsage)
	}
	if argsRequestHelp(args) {
		_, err := fmt.Fprintln(out, timerUsage)
		return err
	}
	op := args[0]
	var req bridge.TimerRequest
	var summary string
	var stdin bool
	fs := flag.NewFlagSet("timer "+op, flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	config := fs.String("config", dingconfig.DefaultPath(), "配置文件")
	switch op {
	case "create", "update":
		fs.StringVar(&req.At, "at", "", "一次性执行时间")
		fs.StringVar(&req.Cron, "cron", "", "五字段 Cron")
		fs.Func("interval-seconds", "固定间隔秒数", func(value string) error {
			seconds, err := strconv.ParseInt(value, 10, 64)
			if err != nil || seconds <= 0 {
				return errors.New("请填写正整数秒")
			}
			req.IntervalSeconds = seconds
			return nil
		})
		fs.StringVar(&req.Send, "send", "", "外发策略")
		fs.BoolVar(&stdin, "stdin", false, "读取完整任务")
		if op == "create" {
			fs.StringVar(&summary, "summary", "", "脚本 CC 任务摘要")
			fs.Func("script-language", "脚本解释器", func(lang string) error {
				if lang != "sh" && lang != "bash" && lang != "python3" {
					return errors.New("请选择 sh、bash 或 python3")
				}
				req.Script = &dingconfig.CCScript{Language: lang}
				return nil
			})
		}
	case "list", "pause", "resume", "delete":
	default:
		return errors.New(timerUsage)
	}
	needsID := op != "list" && op != "create"
	if needsID {
		fs.StringVar(&req.ID, "id", "", "定时 CC ID")
	}
	if err := fs.Parse(args[1:]); err != nil {
		return err
	}
	if fs.NArg() != 0 || needsID && strings.TrimSpace(req.ID) == "" {
		return errors.New(timerUsage)
	}
	switch req.Send {
	case "", "off", dingconfig.SendPolicyApproval, dingconfig.SendPolicyAuto, dingconfig.SendPolicyAlways:
	default:
		return errors.New("--send 请选择 off、approval、auto 或 always")
	}
	if summary != "" && req.Script == nil {
		return errors.New("--summary 仅用于脚本 CC")
	}
	if req.Script != nil {
		req.Script.Summary = strings.TrimSpace(summary)
		if req.IntervalSeconds == 0 {
			req.IntervalSeconds = 60
		}
		if !stdin || req.At != "" || req.Cron != "" || req.IntervalSeconds < 60 || req.IntervalSeconds > 86400 {
			return errors.New("脚本 CC 需用 --stdin 提交，检查间隔 --interval-seconds 为 60 到 86400 秒，不接受 --at 或 --cron")
		}
	}
	hasTime := req.At != "" || req.Cron != "" || req.IntervalSeconds != 0
	if hasTime && !req.ValidSchedule() || op == "create" && (!hasTime || !stdin) {
		return errors.New("请用 --at、--cron 或 --interval-seconds 指定一种时间，创建时须用 --stdin 提供任务")
	}
	if op == "update" && !hasTime && !stdin && req.Send == "" {
		return errors.New("请指定要修改的时间、任务或外发策略")
	}
	if os.Getenv(bridge.ExecIDEnv) != "" || !hasImplicitProxyContext() {
		return errors.New("timer 仅限当前对话的 Proxy 使用，Execution 请将结果交还 Proxy")
	}
	if stdin {
		input := &io.LimitedReader{R: in, N: bridge.MissionInternalMaxBodyBytes + 1}
		raw, err := readNormalizedStdin(input)
		if err != nil {
			return err
		}
		if input.N == 0 {
			return errors.New("定时 CC 的输入过长")
		}
		task := string(raw)
		if req.Script != nil {
			task, req.Script.Code, _ = strings.Cut(task, "\n")
			if strings.TrimSpace(req.Script.Code) == "" || len(req.Script.Code) > bridge.MaxScriptCodeBytes {
				return errors.New("脚本 CC 的 stdin 首行需提供完整交办，从第二行开始提供不超过 32 KiB 的脚本")
			}
		}
		req.Prompt = strings.TrimSpace(task)
		if req.Prompt == "" {
			return errors.New("请通过 --stdin 提供完整的定时任务")
		}
	}

	if _, err := resolveImplicitProxyTurn(*config); err != nil {
		return sanitizeTurnContextError(err)
	}
	var receipt bridge.TimerReceipt
	var result any = &receipt
	switch op {
	case "list":
		result = &struct {
			Timers []bridge.TimerReceipt `json:"timers"`
		}{}
	case "delete":
		result = &struct {
			ID     string `json:"id"`
			Status string `json:"status"`
		}{}
	}
	if err := apiPost(*config, "/api/internal/timer/"+op, req, result); err != nil {
		var server apiError
		if errors.As(err, &server) && strings.HasPrefix(server.Msg, "定时 CC：") {
			return errors.New(server.Msg)
		}
		return sanitizeTurnContextError(err)
	}
	if req.Script != nil && (receipt.ScriptStatus != "pending" || receipt.State != bridge.CCStatePaused || receipt.NextAt != nil) {
		return errors.New("未收到脚本 CC 待确认回执，请先用 timer list 核对")
	}
	if op == "create" && (receipt.ID == "" || receipt.NextAt == nil && receipt.DisabledReason == "") {
		return errors.New("未收到完整的定时 CC 创建回执，请先用 timer list 核对")
	}
	return json.NewEncoder(out).Encode(result)
}
