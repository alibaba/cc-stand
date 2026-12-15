package bridge

import (
	"context"
	"fmt"
	"net/http"
	"runtime"
	"time"

	"github.com/alibaba/cc-stand/platform/dingtalkdws"
)

const dwsInstallJobTimeout = 5 * time.Minute

// handleDWSInstall：
//   - GET 返回当前安装状态，供前端轮询；
//   - POST 在 Windows 上启动受控后台安装（单飞），返回 installing；
//   - 非 Windows 保持旧行为（打开终端执行安装命令）。
func (s *Server) handleDWSInstall(w http.ResponseWriter, r *http.Request) (any, error) {
	switch r.Method {
	case http.MethodGet:
		return s.dwsInstallSnapshot(), nil
	case http.MethodPost:
	default:
		return nil, methodNotAllowed()
	}

	installOS := s.installOS
	if installOS == "" {
		installOS = runtime.GOOS
	}
	if installOS != "windows" {
		command := dingtalkdws.InstallCommandForOS(installOS)
		if err := openDWSCommand(command); err != nil {
			return nil, err
		}
		return DWSInstallState{Status: "opened", Command: command}, nil
	}
	if s.runWindowsInstall == nil {
		return nil, fmt.Errorf("Windows DWS 安装器未初始化")
	}

	target := dwsBinFromConfig(s.configSnapshot())
	s.installMu.Lock()
	if s.installState.Status == "installing" {
		state := s.installState
		s.installMu.Unlock()
		return state, nil
	}
	s.installState = DWSInstallState{
		Status:    "installing",
		Path:      target,
		StartedAt: time.Now().UTC().Format(time.RFC3339),
	}
	state := s.installState
	s.installMu.Unlock()

	go s.runDWSInstallJob(target)
	return state, nil
}

func (s *Server) runDWSInstallJob(target string) {
	defer func() {
		if recovered := recover(); recovered != nil {
			s.installMu.Lock()
			s.installState.Status = "failed"
			s.installState.Error = fmt.Sprintf("安装任务异常: %v", recovered)
			s.installState.FinishedAt = time.Now().UTC().Format(time.RFC3339)
			s.installMu.Unlock()
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), dwsInstallJobTimeout)
	defer cancel()

	result, err := s.runWindowsInstall(ctx, target)
	if err == nil && result == nil {
		err = fmt.Errorf("安装器未返回结果")
	}
	finished := time.Now().UTC().Format(time.RFC3339)

	s.installMu.Lock()
	defer s.installMu.Unlock()
	s.installState.FinishedAt = finished
	if err != nil {
		s.installState.Status = "failed"
		s.installState.Error = err.Error()
		return
	}
	if result.Version == "" || result.Path == "" {
		s.installState.Status = "failed"
		s.installState.Error = "安装器未返回版本或路径，无法确认安装成功"
		return
	}
	s.installState.Status = "success"
	s.installState.Action = result.Action
	s.installState.Version = result.Version
	s.installState.Path = result.Path
	s.installState.Source = result.Source
}

func (s *Server) dwsInstallSnapshot() DWSInstallState {
	s.installMu.Lock()
	defer s.installMu.Unlock()
	if s.installState.Status == "" {
		return DWSInstallState{Status: "idle"}
	}
	return s.installState
}
