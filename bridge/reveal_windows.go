package bridge

import (
	"os/exec"
	"syscall"
)

// revealInExplorer 在资源管理器里选中一个文件。explorer 自己解析命令行，/select, 和路径之间不能有空格，
// 引号也只能包住路径，所以不用 exec 默认的拼法。它打开成功也返回非零，只看能不能启动。
func revealInExplorer(abs string) error {
	cmd := exec.Command("explorer.exe")
	cmd.SysProcAttr = &syscall.SysProcAttr{CmdLine: `explorer.exe /select,"` + abs + `"`}
	return cmd.Start()
}
