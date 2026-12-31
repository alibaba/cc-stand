package bridge

import (
	"errors"
	"io/fs"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/alibaba/cc-stand/bridge/checkpoint"
)

const uiSharePath = "/cc-stand/a2ui/"

// StartUIShare 在主服务开始接受请求前启动独立监听器。只绑定显式地址，不探测网卡。
func (s *Server) StartUIShare(addr, publicURL string) error {
	if addr == "" || s.uiShare != nil {
		return errors.New("请指定唯一的 --share-addr 监听地址")
	}
	web := s.runtimeDistribution().WebFS()
	if web == nil {
		return errors.New("缺少邀请引导页，请先构建控制台")
	}
	page, err := fs.ReadFile(web, "a2ui.html")
	if err != nil {
		return errors.New("找不到 a2ui.html，请重新构建控制台")
	}
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	base, err := uiShareBaseURL(ln.Addr(), publicURL)
	if err != nil {
		_ = ln.Close()
		return err
	}
	s.uiShareURL = base
	s.uiShareDrafts = make(map[string]string)
	s.uiShare = &http.Server{Addr: ln.Addr().String(), Handler: s.uiGuestHandler(page), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := s.uiShare.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("界面分享监听停止", "error", err)
		}
	}()
	return nil
}

func uiShareBaseURL(addr net.Addr, publicURL string) (string, error) {
	if publicURL != "" {
		u, err := url.Parse(publicURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || strings.ContainsAny(publicURL, "?#") || (u.Path != "" && u.Path != "/") {
			return "", errors.New("--share-url 需要 HTTP(S) 源地址，例如 https://forms.example.org")
		}
		return u.Scheme + "://" + u.Host, nil
	}
	if tcp, ok := addr.(*net.TCPAddr); !ok || tcp.IP.IsUnspecified() {
		return "", errors.New("请用 --share-addr 绑定具体地址，或用 --share-url 指定访问地址")
	}
	return "http://" + addr.String(), nil
}

func (s *Server) handleUIShare(w http.ResponseWriter, r *http.Request) (any, error) {
	w.Header().Set("Cache-Control", "no-store")
	if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodDelete {
		return nil, methodNotAllowed()
	}
	if r.Header.Get("Origin") != "" && !s.isSameOriginBrowserControl(r) {
		return nil, httpError{status: 403, msg: "请在本机控制台管理分享"}
	}
	if err := s.checkManagement(r, checkpoint.OpUIShare); err != nil {
		return nil, err
	}
	id := strings.TrimSpace(r.URL.Query().Get("instance_id"))
	if id == "" {
		return nil, uiInvalid("请指定界面 instance_id")
	}
	enabled := s.uiShare != nil
	if r.Method == http.MethodDelete {
		s.uiShareMu.Lock()
		defer s.uiShareMu.Unlock()
		if err := s.engine.store.revokeUIInvitation(id); err != nil {
			return nil, err
		}
		delete(s.uiShareDrafts, id)
		return map[string]bool{"enabled": enabled}, nil
	}
	create := r.Method == http.MethodPost
	if create && !enabled {
		return nil, httpError{status: 409, msg: "分享未开启，请用 server --share-addr 指定独立监听地址"}
	}
	u, err := s.engine.uiInstance(id)
	if err != nil {
		return nil, err
	}
	preview, paths, err := publicUI(u)
	if err != nil {
		return nil, err
	}
	if create {
		var input struct {
			Version int      `json:"version"`
			Paths   []string `json:"public_paths"`
		}
		if decodeStrictInternalJSON(r, &input) != nil || input.Version < 1 || input.Paths == nil {
			return nil, uiInvalid("请确认版本和公开字段")
		}
		slices.Sort(input.Paths)
		if input.Version != u.Version || !slices.Equal(paths, input.Paths) {
			return nil, httpError{status: 409, msg: "题面或公开字段已变化，请重新确认"}
		}
	}
	// 预览、签发和撤销串行处理候选凭据。访客只查询已持久化的邀请。
	s.uiShareMu.Lock()
	defer s.uiShareMu.Unlock()
	invite, err := s.engine.store.uiInvitation(u, paths, create, s.uiShareDrafts[id])
	if err != nil {
		return nil, err
	}
	res := map[string]any{"enabled": enabled, "version": u.Version, "public_paths": paths, "preview": preview}
	if invite != nil {
		delete(s.uiShareDrafts, id)
		res["guest_id"] = invite.guestID
		if enabled {
			res["url"] = s.uiShareURL + uiSharePath + "#" + invite.token
		}
	} else if enabled && r.URL.Query().Get("draft") == "1" {
		token := s.uiShareDrafts[id]
		if token == "" {
			token, err = newUIShareToken()
			if err != nil {
				return nil, err
			}
			s.uiShareDrafts[id] = token
		}
		res["draft_url"] = s.uiShareURL + uiSharePath + "#" + token
	}
	return res, nil
}

// 引导页只负责唤起应用。访客监听不挂载控制台资源、管理接口或通用静态文件服务。
func (s *Server) uiGuestHandler(page []byte) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+uiSharePath+"{$}", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(page)
	})
	for path, method := range map[string]string{"surface": http.MethodGet, "action": http.MethodPost} {
		handler := uiGuestCORS(method, s.json(s.handleUIGuest))
		mux.HandleFunc(method+" "+uiSharePath+path, handler)
		mux.HandleFunc("OPTIONS "+uiSharePath+path, handler)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		mux.ServeHTTP(w, r)
	})
}

// 对方的 cc-stand 运行在对方自己的回环端口。只向本机控制台开放这两个请求，
// 不允许携带浏览器凭据；实际请求仍须通过每张界面的邀请校验。
func uiGuestCORS(method string, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Add("Vary", "Origin")
		origin := r.Header.Get("Origin")
		if origin != "" || r.Method == http.MethodOptions {
			u, err := url.Parse(origin)
			if err != nil || (u.Scheme != "http" && u.Scheme != "https") || !isLoopbackBindAddr(u.Hostname()) ||
				origin != u.Scheme+"://"+u.Host {
				http.Error(w, "请用本机 cc-stand 打开邀请", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
		}
		if r.Method == http.MethodOptions {
			if r.Header.Get("Access-Control-Request-Method") != method {
				w.WriteHeader(http.StatusMethodNotAllowed)
				return
			}
			w.Header().Set("Access-Control-Allow-Methods", method)
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, X-CC-Participant")
			w.Header().Set("Access-Control-Max-Age", "600")
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next(w, r)
	}
}

var uiParticipantKey = regexp.MustCompile(`^[0-9a-f]{32}$`)

func (s *Server) handleUIGuest(w http.ResponseWriter, r *http.Request) (any, error) {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	if !ok || token == "" {
		return nil, uiInviteExpired()
	}
	invite, err := s.engine.store.uiInvitationByToken(token)
	if err != nil {
		return nil, uiGuestError(err)
	}
	if invite == nil {
		return nil, uiInviteExpired()
	}
	participant := ""
	if key := r.Header.Get("X-CC-Participant"); uiParticipantKey.MatchString(key) {
		participant = "guest:" + invite.guestID + ":" + key
	}
	if r.Method == http.MethodGet {
		u, err := s.engine.uiView(invite.instanceID, participant)
		if err != nil {
			return nil, uiGuestError(err)
		}
		if u.Submission == nil && r.URL.Query().Get("version") == strconv.Itoa(u.Version) {
			return map[string]bool{"unchanged": true}, nil
		}
		view, err := invite.view(u)
		if err != nil {
			return nil, uiGuestError(err)
		}
		out := map[string]any{"summary": view.Summary, "version": view.Version, "messages": view.Messages, "surface_id": view.SurfaceID, "instance_id": view.InstanceID, "guest_id": invite.guestID}
		if len(view.SubmitActions) > 0 {
			out["submit_actions"] = view.SubmitActions
			if view.Submission != nil {
				out["submission"] = view.Submission
			}
		}
		return out, nil
	}
	r.Body = http.MaxBytesReader(w, r.Body, 1<<20)
	var req UIActionRequest
	if decodeStrictInternalJSON(r, &req) != nil || req.InstanceID != "" && req.InstanceID != invite.instanceID {
		return nil, uiInvalid("请检查操作内容")
	}
	req.InstanceID = invite.instanceID
	if _, err := s.applyUIAction(req, invite, participant); err != nil {
		return nil, uiGuestError(err)
	}
	return map[string]bool{"accepted": true}, nil
}

func uiInviteExpired() error {
	return httpError{status: 410, msg: "邀请已失效，请联系分享人"}
}

func uiGuestError(err error) error {
	if e, ok := err.(httpError); ok {
		switch e.status {
		case 410, 404:
			return uiInviteExpired()
		case 409:
			return httpError{status: 409, msg: "已提交或内容已更新，请刷新"}
		case 400, 403:
			return uiInvalid("操作未被接受，请检查输入")
		}
	}
	return httpError{status: 503, msg: "暂时无法处理，请稍后重试"}
}
