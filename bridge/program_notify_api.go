package bridge

import (
	"net"
	"net/http"
	"strings"
)

// ProgramNotifyReply 是内部 HTTP 形状：冻结信封 + 仅供 stderr 的诊断。
// CLI 只把信封部分写进 stdout（交接契约·通知面的信封键序）。
type ProgramNotifyReply struct {
	ProgramNotifyEnvelope
	Diagnostics string `json:"diagnostics,omitempty"`
}

// handleProgramNotify accepts trusted local callers. Source labels are not
// authenticated identities. Existing subscription rules govern all deliveries;
// this endpoint does not grant the owner's manual-send authority.
func (s *Server) handleProgramNotify(w http.ResponseWriter, r *http.Request) (any, error) {
	if r.Method != http.MethodPost {
		return nil, methodNotAllowed()
	}
	// 先解析再鉴权：request_id 只在参数不可解析（invalid_request）时才允许为
	// null，其余未受理码都必须原样回显（交接契约·通知面：request_id 回显判据）。
	var req ProgramNotifyRequest
	if err := decodeMissionInternalJSON(w, r, &req); err != nil {
		// 非法请求体也不新造错误码：invalid_request，尽量回显已解析到的 request_id。
		outcome := programNotifyInvalidRequest(strings.TrimSpace(req.RequestID), "请求体不可解析："+err.Error())
		return ProgramNotifyReply{ProgramNotifyEnvelope: outcome.Envelope, Diagnostics: outcome.Diagnostics}, nil
	}
	if !programNotifyCallerIsLocal(r) {
		outcome := programNotifyNotAccepted(strings.TrimSpace(req.RequestID), ProgramNotifyCodeNotAuthorized,
			"程序通知入口只接受本机调用（调用方按构造是同机 cc-stand CLI）；来源名不是凭证")
		return ProgramNotifyReply{ProgramNotifyEnvelope: outcome.Envelope, Diagnostics: outcome.Diagnostics}, nil
	}
	outcome, err := s.engine.SubmitProgramNotification(r.Context(), req)
	if err != nil {
		// 内部异常按交接契约·通知面的 internal_error 形状：stdout 为空、退出非 0、
		// stderr 说明原因。
		return nil, err
	}
	return ProgramNotifyReply{ProgramNotifyEnvelope: outcome.Envelope, Diagnostics: outcome.Diagnostics}, nil
}

func programNotifyCallerIsLocal(r *http.Request) bool {
	if r == nil {
		return false
	}
	host, _, err := net.SplitHostPort(strings.TrimSpace(r.RemoteAddr))
	if err != nil {
		host = strings.TrimSpace(r.RemoteAddr)
	}
	ip := net.ParseIP(strings.Trim(host, "[]"))
	return ip != nil && ip.IsLoopback()
}
