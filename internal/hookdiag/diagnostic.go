// Package hookdiag carries startup failures without forwarding credentials,
// YAML excerpts, database paths or arbitrary child output to the UI.
package hookdiag

import (
	"errors"
	"fmt"
	"os"
	"syscall"
)

type Diagnostic struct {
	Type    string        `json:"type"`
	Message string        `json:"message"`
	Errno   syscall.Errno `json:"errno,omitempty"`
	SQLite  int           `json:"sqlite,omitempty"`
}

const (
	Config      = "wechat-cli: load config"
	Permissions = "wechat-cli: config permissions"
	Queue       = "wechat-cli: open queue.db"
	Bind        = "wechat-cli: bind"
	Heartbeat   = "wechat-cli: write heartbeat"
)

func New(stage, kind string, err error) Diagnostic {
	d := Diagnostic{Type: kind, Message: stage}
	var db interface{ Code() int }
	switch {
	case errors.As(err, &d.Errno):
	case errors.As(err, &db):
		d.SQLite = db.Code()
	case stage == Config && errors.Is(err, os.ErrPermission):
		d.Message = Permissions
	}
	return d
}

// Reason accepts only the protocol's known messages, including older CLIs.
func (d Diagnostic) Reason() string {
	var reason string
	switch d.Message {
	case Config, "wechat-cli: auth":
		reason = "wechat-cli: cannot load profile or credentials; check config.yaml and access permissions"
	case Permissions:
		reason = "wechat-cli: config.yaml or credentials are not private; check owner and ACL"
	case Queue, Heartbeat:
		reason = d.Message + " failed"
	case Bind:
		reason = "wechat-cli: bind failed"
		switch d.Errno {
		case syscall.EACCES, 10013:
			reason += " (access denied, port may be reserved; choose another port or 0)"
		case syscall.EADDRINUSE, 10048:
			reason += " (port in use; choose another port or 0)"
		}
	case "wechat-cli: io", "wechat-cli: validation":
		reason = d.Message
	default:
		return ""
	}
	if d.Errno != 0 {
		return fmt.Sprintf("%s: %s (%d)", reason, d.Errno.Error(), d.Errno)
	}
	if d.SQLite != 0 {
		return fmt.Sprintf("%s (SQLite %d)", reason, d.SQLite)
	}
	return reason
}
