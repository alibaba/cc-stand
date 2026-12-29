package bridge

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
	"github.com/alibaba/cc-stand/bridge/tree"
)

func startDetached(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	go func() { _ = cmd.Wait() }()
	return nil
}

// revealLocal 在系统的文件管理器里打开目录、打开所在目录并选中这一项，或用默认应用打开文件。测试里替换掉。
var revealLocal = func(target string, selectItem bool) error {
	switch runtime.GOOS {
	case "darwin":
		if selectItem {
			return startDetached(exec.Command("open", "-R", target))
		}
		return startDetached(exec.Command("open", target))
	case "windows":
		if selectItem {
			return startDetached(exec.Command("explorer", "/select,"+target))
		}
		if info, err := os.Stat(target); err == nil && !info.IsDir() {
			return startDetached(exec.Command("rundll32", "url.dll,FileProtocolHandler", target))
		}
		return startDetached(exec.Command("explorer", target))
	default:
		if _, err := exec.LookPath("xdg-open"); err != nil {
			return err
		}
		if selectItem {
			target = filepath.Dir(target)
		}
		return startDetached(exec.Command("xdg-open", target))
	}
}

func (s *Server) requireOwnerPost(r *http.Request) error {
	if r.Method != http.MethodPost {
		return methodNotAllowed()
	}
	return managementDecisionError(checkpoint.CheckPolicy(checkpoint.OwnerOnly, requestFacts{server: s, request: r}))
}

// handleDataDirOpen 在本机打开数据目录：设置页「数据目录」那一行用，只给本人。
func (s *Server) handleDataDirOpen(_ http.ResponseWriter, r *http.Request) (any, error) {
	if err := s.requireOwnerPost(r); err != nil {
		return nil, err
	}
	dir := strings.TrimSpace(s.configSnapshot().Runtime.DataDir)
	if dir == "" {
		return nil, httpError{status: http.StatusConflict, msg: "没有配置数据目录"}
	}
	if info, err := os.Stat(dir); err != nil || !info.IsDir() {
		return nil, httpError{status: http.StatusNotFound, msg: "找不到数据目录"}
	}
	if err := revealLocal(dir, false); err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: fmt.Sprintf("打不开数据目录：%v", err)}
	}
	return map[string]string{"status": "opened"}, nil
}

// handleTreeReveal 在访达里显示知识库里的一项（打开它所在的目录并选中它）：目录树右键菜单用，只给本人。
// 路径按树上的相对路径给，落在哪个 Stand 里就按那个 Stand 解析，不能跑出工作区。
func (s *Server) handleTreeReveal(r *http.Request) (any, error) {
	if err := s.requireOwnerPost(r); err != nil {
		return nil, err
	}
	var body struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		return nil, httpError{status: http.StatusBadRequest, msg: "请求格式无效"}
	}
	workspace, err := s.workspaceOrError()
	if err != nil {
		return nil, err
	}
	stands, err := workspace.Stands()
	if err != nil {
		return nil, err
	}
	path := strings.Trim(strings.TrimSpace(body.Path), "/")
	var owner *tree.Stand
	for i := range stands {
		stand := &stands[i]
		if stand.Path != "" && path != stand.Path && !strings.HasPrefix(path, stand.Path+"/") {
			continue
		}
		if owner == nil || len(stand.Path) > len(owner.Path) {
			owner = stand
		}
	}
	if owner == nil {
		return nil, httpError{status: http.StatusNotFound, msg: "找不到这一项"}
	}
	abs, err := workspace.Abs(owner.ID, strings.TrimPrefix(strings.TrimPrefix(path, owner.Path), "/"))
	if errors.Is(err, tree.ErrInvalidPath) || errors.Is(err, tree.ErrNotFound) {
		return nil, httpError{status: http.StatusNotFound, msg: "找不到这一项"}
	}
	if err != nil {
		return nil, err
	}
	if _, err := os.Stat(abs); errors.Is(err, os.ErrNotExist) {
		return nil, httpError{status: http.StatusNotFound, msg: "找不到这一项"}
	}
	if err := revealLocal(abs, path != ""); err != nil {
		return nil, httpError{status: http.StatusInternalServerError, msg: fmt.Sprintf("打不开：%v", err)}
	}
	return map[string]string{"status": "opened"}, nil
}
