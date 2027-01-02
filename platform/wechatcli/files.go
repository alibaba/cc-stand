package wechatcli

import (
	"context"
	"errors"
	"path/filepath"
	"strconv"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

const mediaTimeout = 22 * time.Minute

var filesOff = owner.Say("wechat.files_off", "WeChat only takes files from a web address. Turn on file sending in wechat-cli.")

// Attachments depends on the owner's choice to lend files to WTAPI through
// the public callback address. WTAPI cannot take an upload from this device.
func (a *Adapter) Attachments([]string) p.Attachments {
	a.mu.Lock()
	ready := a.active.ImageSendReady
	host := a.active.FilesHost
	a.mu.Unlock()
	if host == "" && ready {
		return p.Attachments{Send: true, FileSetupRequired: true, Image: p.MediaNative, MaxBytes: 20 << 20, ImageMaxBytes: 20 << 20}.Noted(owner.Say("wechat.images_only", "Images only"))
	}
	if host == "" {
		off := p.NoFiles(filesOff)
		off.FileSetupRequired = true
		return off
	}
	return p.Attachments{
		Send: true, MaxBytes: 100 << 20,
		Image: p.MediaNative, ImageMaxBytes: 20 << 20,
		Video: p.MediaNative, VideoTypes: []string{"mp4", "m4v"}, VideoPoster: true,
	}.Noted(owner.Say("wechat.files_note", "WTAPI fetches it once through {host}.", "host", host))
}

// SetFiles turns lending on for a public base address, or off when it is empty.
func (a *Adapter) SetFiles(ctx context.Context, account, publicBase string) (string, error) {
	args := []string{"hook", "files", "--off"}
	if publicBase != "" {
		args = []string{"hook", "files", "--public-base", publicBase}
	}
	return a.setFiles(ctx, account, args...)
}

// UseCallbackForFiles keeps the existing callback address inside wechat-cli.
func (a *Adapter) UseCallbackForFiles(ctx context.Context, account string) (string, error) {
	if account == "" {
		return "", cli.Reject()
	}
	return a.setFiles(ctx, account, "hook", "files", "--use-callback")
}

func (a *Adapter) setFiles(ctx context.Context, account string, args ...string) (string, error) {
	var res struct {
		Host string `json:"files_host"`
	}
	if e := a.callFor(ctx, 90*time.Second, account, &res, args...); e != nil {
		return "", e
	}
	a.mu.Lock()
	if a.active.Account == "" && account != "" {
		a.active.Account = account
	}
	if a.active.Account == account {
		a.active.FilesHost = res.Host
	}
	a.mu.Unlock()
	return res.Host, nil
}

// Unreachable reports that the public address does not lead to this receiver.
func Unreachable(e error) bool {
	var failure cli.Failure
	return errors.As(e, &failure) && failure.Kind == "unreachable"
}

func prepareFile(o p.Outbound) error {
	valid := o.MediaType == "file" || o.MediaType == "image" || o.MediaType == "video" && o.PosterPath != ""
	if !valid || o.Source.Profile == "" || o.Source.ConversationID == "" || o.AITag || o.Quote || o.Thread || o.Text != "" || len(o.Mentions) > 0 || !filepath.IsAbs(o.FilePath) {
		return cli.Reject()
	}
	return nil
}

func (a *Adapter) deliverFile(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	rejected := p.Delivery{State: p.DeliveryRejected}
	// One WTAPI request fetches and sends. It cannot be withdrawn half way.
	ctx, e := p.CommitTransfer(ctx)
	if e != nil {
		return rejected, e
	}
	args := []string{"messages", "send-media", "--operation-id", o.OperationID, "--to", o.Source.ConversationID,
		"--kind", o.MediaType, "--path", o.FilePath, "--name", filepath.Base(o.FilePath)}
	if o.MediaType == "video" {
		args = append(args, "--cover", o.PosterPath, "--duration-ms", strconv.FormatInt(o.DurationMS, 10))
	}
	var res struct{ NewMsgID string }
	if e := a.callFor(ctx, mediaTimeout, o.Source.Profile, &res, args...); e != nil {
		if p.IsUnknownMutation(e) {
			return p.Delivery{}, e
		}
		rejected.Explain(owner.Say("wechat.file_refused", "WTAPI did not accept this file. Nothing was sent."))
		var failure cli.Failure
		if errors.As(e, &failure) {
			switch failure.Kind {
			case "files_off":
				rejected.Explain(filesOff)
			case "unreachable", "unfetched":
				rejected.Explain(owner.Say("wechat.file_unfetched", "WTAPI could not reach this device through your public address, so nothing was sent. Check the tunnel in wechat-cli."))
			}
		}
		return rejected, e
	}
	if res.NewMsgID == "" {
		return p.Delivery{}, cli.Unknown()
	}
	return p.Delivery{State: p.DeliveryConfirmed, MessageID: res.NewMsgID, Receipt: p.SendReceipt{Profile: o.Source.Profile, ConversationID: o.Source.ConversationID, OpenMessageID: res.NewMsgID}}, nil
}
