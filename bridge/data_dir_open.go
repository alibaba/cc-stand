package bridge

import (
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

// revealLocal 在系统的文件管理器里打开目录，或者打开所在目录并选中这一项（访达、资源管理器、xdg-open）。测试里替换掉。
var revealLocal = func(target string, selectItem bool) error {
	switch runtime.GOOS {
	case "darwin":
		if selectItem {
			return exec.Command("open", "-R", target).Start()
		}
		return exec.Command("open", target).Start()
	case "windows":
		if selectItem {
			return exec.Command("explorer", "/select,"+target).Start()
		}
		return exec.Command("explorer", target).Start()
	default:
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return err
		}
		if selectItem {
			target = filepath.Dir(target)
		}
		return exec.Command("xdg-open", target).Start()
	}
}

func (s *Server) requireOwnerPost(r *http.Request) error {
	if r.Method != http.MethodPost {
		return methodNotAllowed()
	}
	return managementDecisionError(checkpoint.CheckPolicy(checkpoint.OwnerOnly, requestFacts{server: s, request: r}))
}

// handleDataDirOpen 在本机打开数据目录：设置「存储」页用，只给本人。
func (s *Server) handleDataDirOpen(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireOwnerPost(r); err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(s.configSnapshot().Runtime.DataDir)
	if dir == "" {
		return nil, httpError{status: http.StatusConflict, msg: "没有配置数据目录"}
	}
	if err := revealLocal(dir, false); err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: fmt.Sprintf("打不开数据目录：%v", err)}
	}
	return map[string]string{"status": "opened"}, nil
}
