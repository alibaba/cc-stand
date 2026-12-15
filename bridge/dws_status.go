package bridge

import (
	"context"
	"encoding/base64"
	"encoding/binary"

	"fmt"

	"os/exec"

	"runtime"
	"sort"
	"strings"
	"time"
	"unicode/utf16"

	"github.com/alibaba/cc-stand/dingconfig"
	platformapi "github.com/alibaba/cc-stand/platform"
	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

func dwsBinFromConfig(cfg *dingconfig.Config) string {
	pcfg := cfg.Platforms["dingtalkdws"]
	bin, _ := pcfg.Options["dws_bin"].(string)
	return dingtalkdws.ResolveBinPath(bin)
}

// DWSBinFromConfig 供 CLI 的 install-bundled 复用与 server 一致的 bin 解析。
func DWSBinFromConfig(cfg *dingconfig.Config) string {
	return dwsBinFromConfig(cfg)
}

func dwsStatus(ctx context.Context, cfg *dingconfig.Config) DWSStatusResponse {
	return dwsStatusWithIdentities(ctx, cfg, nil)
}

func dwsStatusWithIdentities(ctx context.Context, cfg *dingconfig.Config, cached map[string]*platformapi.SelfInfo) DWSStatusResponse {
	bin := dwsBinFromConfig(cfg)
	status := DWSStatusResponse{
		Bin:            bin,
		InstallCommand: dingtalkdws.InstallCommandForOS(runtime.GOOS),
		LoginCommand:   dingtalkdws.LoginCommand,
		MinimumVersion: dingtalkdws.MinimumVersion,
		Authorization:  dwsAuthorizationPrerequisiteSummary(false, false),
	}
	if !dingtalkdws.ExecutableExists(bin) {
		status.AuthError = &DWSAvailabilityIssue{
			Kind:    "not_installed",
			Message: "DWS CLI 未安装或不可执行。",
			Hint:    "请先安装 DWS CLI，再执行登录。",
			Action:  "install_dws",
		}
		return status
	}
	status.Installed = true

	cmdCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if authenticated, err := dingtalkdws.AuthStatus(cmdCtx, bin); err != nil {
		status.AuthError = classifyDWSAvailabilityError(err)
	} else {
		status.Authenticated = authenticated
		if !status.Authenticated {
			status.AuthError = &DWSAvailabilityIssue{
				Kind:    "not_authenticated",
				Message: "DWS 登录态不可用。",
				Hint:    "请重新登录 DWS。",
				Action:  dingtalkdws.LoginCommand,
			}
		}
	}
	status.Authorization = dwsAuthorizationPrerequisiteSummary(status.Authenticated, false)

	if version, err := dingtalkdws.Version(cmdCtx, bin); err == nil {
		{
			status.Version = version
			if actual := dingtalkdws.VersionString(version); actual != "" {
				status.VersionOK = dingtalkdws.VersionAtLeast(actual, dingtalkdws.MinimumVersion)
				if !status.VersionOK {
					status.VersionError = &DWSAvailabilityIssue{
						Kind:    "version_too_old",
						Message: fmt.Sprintf("DWS %s 版本过低，cc-stand 最低要求 %s。", actual, dingtalkdws.MinimumVersion),
						Hint:    "请点击“一键升级并修复”，升级后会自动复检搜索和消息拉取。",
						Action:  "fix_dws",
					}
				}
			}
		}
	}

	// 旧版本没有 profile 命令。版本不满足时直接提示升级，不再把
	// unknown command 误分类为身份异常或重新登录问题。
	if status.Authenticated && status.VersionOK {
		pcfg := cfg.Platforms["dingtalkdws"]
		opts := make(map[string]any, len(pcfg.Options)+1)
		for key, value := range pcfg.Options {
			opts[key] = value
		}
		opts["dws_bin"] = bin
		adapter := dingtalkdws.New(opts)
		status.Authorization = dwsAuthorizationReadySummary(0)
		profiles, profileErr := adapter.ProfileTags(cmdCtx)
		if profileErr == nil {
			status.Authorization.ProfileCount = len(profiles)
		}
		infos, identityErr := adapter.ResolveSelfProfiles(cmdCtx, cached)
		status.profileSelfInfo = infos
		status.IdentityCount = len(infos)
		for _, profile := range profiles {
			status.IdentityProfiles = append(status.IdentityProfiles, identityProfileStatus(profile, infos[profile], cached[profile].HasIdentity()))
		}
		if active, err := adapter.ActiveProfiles(cmdCtx); err == nil {
			for i := range status.IdentityProfiles {
				for _, profile := range active {
					if profile.Profile == status.IdentityProfiles[i].Profile {
						status.IdentityProfiles[i].Organization = profile.Organization
						break
					}
				}
			}
		}
		if err := identityErr; err == nil {
			if self := infos[""]; self != nil {
				// 只把稳定 primary profile 的身份暴露给旧版 self 字段。
				status.SelfOK = true
				status.Self = self
				status.primarySelf = !cached[""].HasIdentity()
			} else if len(infos) > 0 {
				// 显式 profiles-only 配置没有 primary 语义。状态页仍可显示
				// 一个已认证身份，但调用方不得把它写入 primary 缓存。
				keys := make([]string, 0, len(infos))
				for profile := range infos {
					keys = append(keys, profile)
				}
				sort.Strings(keys)
				status.SelfOK = true
				status.Self = infos[keys[0]]
			} else {
				// fallback 验证认证 OK 但拿不到身份(get-self 失败,unread-conversations 成功)
				status.SelfDegraded = true
			}
		} else if cached[""].HasIdentity() {
			status.SelfOK = true
			status.Self = cached[""]
			status.IdentityCount = 1
			status.IdentityProfiles = append(status.IdentityProfiles, identityProfileStatus("", status.Self, true))
		} else if self, fallbackErr := adapter.GetSelf(cmdCtx); fallbackErr == nil && self.HasIdentity() {
			// Older/single-profile DWS deployments may not expose profile list.
			// The current identity is enough for health display, but deliberately
			// remains non-primary so it cannot overwrite the stable primary cache.
			status.SelfOK = true
			status.Self = self
			status.IdentityCount = 1
		} else {
			status.SelfError = classifyDWSAvailabilityError(err)
		}
	}
	if status.SelfOK {
		status.SelfSource = identitySource(status.Self)
	}
	if status.Authenticated && status.VersionOK && len(status.IdentityProfiles) == 0 && !status.SelfOK {
		status.IdentityProfiles = []DWSIdentityProfile{identityProfileStatus("", nil, false)}
	}
	return status
}

func identitySource(info *platformapi.SelfInfo) string {
	if info == nil {
		return ""
	}
	if info.Source != "" {
		return info.Source
	}
	return "cache"
}

func identityProfileStatus(profile string, info *platformapi.SelfInfo, cached bool) DWSIdentityProfile {
	status := DWSIdentityProfile{Profile: profile, Ready: info.HasIdentity(), Cached: cached}
	if status.Ready {
		status.Source = identitySource(info)
		status.Message = "账号身份已就绪，真实消息按订阅规则触发。"
		if cached {
			status.Message = "已使用保存的账号身份，身份接口异常不会阻止真实消息触发。"
		} else if status.Source == "conversations" {
			status.Message = "已从未读单聊自动确认账号身份。"
		}
	} else {
		status.Message = "暂未从未读单聊确认本人身份；公共账号可能不支持身份接口。已验证的 @我仍可触发，请填写本账号的 openDingTalkId 补全本人识别。"
	}
	return status
}

func openDWSCommand(command string) error {
	switch runtime.GOOS {
	case "darwin":
		script := `tell application "Terminal" to do script ` + appleScriptQuote(command)
		return exec.Command("osascript", "-e", script).Start()
	case "windows":
		return exec.Command("cmd", windowsPowerShellStartArgs(command)...).Start()
	default:
		for _, terminal := range []string{"x-terminal-emulator", "gnome-terminal", "konsole"} {
			if path, err := exec.LookPath(terminal); err == nil {
				return exec.Command(path, "-e", "sh", "-lc", command+"; exec sh").Start()
			}
		}
		return fmt.Errorf("当前环境未找到图形终端（多见于无头服务器/容器/云编码沙箱），无法自动打开安装/登录窗口。请在服务器终端手动执行：\n%s\n若你仅通过浏览器远程访问、没有服务器 shell 权限，可在服务器上运行 `npx cc-stand init-config` 由 bootstrap 完成 DWS 安装。", command)
	}
}

func windowsPowerShellStartArgs(command string) []string {
	units := utf16.Encode([]rune(command))
	encoded := make([]byte, len(units)*2)
	for i, unit := range units {
		binary.LittleEndian.PutUint16(encoded[i*2:], unit)
	}
	return []string{
		"/C", "start", "powershell", "-NoExit", "-ExecutionPolicy", "Bypass",
		"-EncodedCommand", base64.StdEncoding.EncodeToString(encoded),
	}
}

func dwsFix(ctx context.Context, cfg *dingconfig.Config, upgrade bool) (map[string]any, error) {
	bin := dwsBinFromConfig(cfg)
	if !dingtalkdws.ExecutableExists(bin) {
		return nil, fmt.Errorf("DWS CLI 未安装，请先执行安装")
	}

	fixCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	result := map[string]any{"status": "ok", "action": "cache_refresh"}

	if upgrade {
		if err := upgradeDWS(fixCtx, bin); err != nil {
			return nil, err
		}
		result["action"] = "upgrade"
	}

	if err := dingtalkdws.RefreshCache(fixCtx, bin); err != nil {
		return nil, fmt.Errorf("dws cache refresh 失败: %w", err)
	}
	return result, nil
}

func verifyDWSReads(ctx context.Context, cfg *dingconfig.Config, self *platformapi.SelfInfo) error {
	pcfg := cfg.Platforms["dingtalkdws"]
	opts := make(map[string]any, len(pcfg.Options)+1)
	for key, value := range pcfg.Options {
		opts[key] = value
	}
	opts["dws_bin"] = dwsBinFromConfig(cfg)
	adapter := dingtalkdws.New(opts)
	// Public accounts do not necessarily have an employee directory entry.
	if keyword := self.ComparableUserID(); keyword != "" {
		if _, err := adapter.SearchPeople(ctx, keyword, 1); err != nil {
			return fmt.Errorf("升级后复检 DWS 搜索失败: %w", err)
		}
	}
	if _, err := adapter.UnreadConversations(ctx, 1, true); err != nil {
		return fmt.Errorf("升级后复检 DWS 消息拉取失败: %w", err)
	}
	return nil
}

func appleScriptQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	s = strings.ReplaceAll(s, `"`, `\"`)
	return `"` + s + `"`
}

var runDWSOfficialInstaller = dingtalkdws.OfficialInstaller

func upgradeDWS(ctx context.Context, bin string) error {
	return dingtalkdws.Upgrade(ctx, bin, runDWSOfficialInstaller)
}
