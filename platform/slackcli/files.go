package slackcli

import (
	"context"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	cli "github.com/alibaba/cc-stand/internal/cliio"
	"github.com/alibaba/cc-stand/internal/owner"
	p "github.com/alibaba/cc-stand/platform"
)

// Slack accepts files up to 1 GB on every plan.
const maxFile = 1 << 30

type fileInfo struct {
	Transcription             any `json:"transcription"`
	ID, Name, Title, Mimetype string
	Size                      int64
	Download                  string  `json:"url_private_download"`
	Private                   string  `json:"url_private"`
	Poster                    string  `json:"thumb_video"`
	Duration                  float64 `json:"duration_ms"`
}

func (*Adapter) Attachments(scopes []string) p.Attachments {
	if slices.Contains(scopes, "files:read") && !slices.Contains(scopes, "files:write") {
		return p.NoFiles(noUpload)
	}
	return p.Attachments{Send: true, MaxBytes: maxFile, Image: p.MediaNative, Video: p.MediaNative}
}

var fileID = regexp.MustCompile(`^F[A-Z0-9_]+$`)

func fileHost(raw string) string {
	u, e := url.Parse(raw)
	if e != nil || u.Scheme != "https" || u.User != nil || u.Host != u.Hostname() || u.Opaque != "" || strings.ContainsAny(raw, "\\\r\n\t ") || u.Query().Has("redir") {
		return ""
	}
	return strings.ToLower(u.Hostname())
}
func slackURL(raw string) bool {
	switch fileHost(raw) {
	case "files.slack.com", "files-origin.slack.com", "files-edge.slack.com":
		return true
	}
	return false
}
func signedCDN(raw string) bool {
	h := fileHost(raw)
	return !strings.HasPrefix(h, ".") && !strings.Contains(h, "..") && (strings.HasSuffix(h, ".slack-files.com") || strings.HasSuffix(h, ".slack-edge.com"))
}

// Keep signed file URLs out of the renderer, event journal and database.
// On cache eviction or restart, resolve the ID with this workspace's token.
func (a *Adapter) attachment(f fileInfo) p.Attachment {
	kind := "file"
	if strings.HasPrefix(f.Mimetype, "image/") {
		kind = "image"
	} else if strings.HasPrefix(f.Mimetype, "video/") {
		kind = "video"
	}
	item := p.Attachment{Kind: kind, FileName: first(f.Name, f.Title, "Attachment"), MimeType: f.Mimetype, Size: f.Size}
	if strings.HasPrefix(f.Mimetype, "audio/") {
		item.Kind = "audio"
		item.DurationMS = int64(f.Duration)
		item.Transcript = p.VoiceText(map[string]any{"transcription": f.Transcription})
	}
	if fileID.MatchString(f.ID) {
		item.ResourceID = f.ID
		if a.files == nil || len(a.files) >= 2048 {
			a.files = map[string]string{}
		}
		if link := first(f.Download, f.Private); slackURL(link) {
			a.files[f.ID] = link
		}
		if kind == "video" {
			item.DurationMS = int64(f.Duration)
			if slackURL(f.Poster) {
				item.PosterID = f.ID + posterSuffix
				a.files[item.PosterID] = f.Poster
			}
		}
	}
	return item
}

// The cover of a video has no file ID of its own.
const posterSuffix = "/poster"

// Resolve credentials and the private URL together. No mutable adapter
// state (or lock) is needed while streaming the response to disk.
func (a *Adapter) mediaSource(ctx context.Context, profile, id, expired string) (string, string, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if profile == "" || profile != a.team || !a.validToken() {
		return "", "", cli.Reject()
	}
	// A concurrent refresh may already have replaced the failed credential.
	if a.auth.Refresh != "" && (a.token == expired || a.refreshDue()) {
		if err := a.refresh(ctx); err != nil {
			return "", "", err
		}
	}
	if a.files[id] == "" {
		var data struct{ File fileInfo }
		if a.apiLocked(ctx, "files.info", object{"file": strings.TrimSuffix(id, posterSuffix)}, &data) != nil || data.File.ID != strings.TrimSuffix(id, posterSuffix) {
			return "", "", cli.Reject()
		}
		a.attachment(data.File)
	}
	link := a.files[id]
	if !slackURL(link) {
		return "", "", cli.Reject()
	}
	return link, a.token, nil
}
func (a *Adapter) DownloadMedia(ctx context.Context, m p.Message, id, path string) error {
	i := slices.IndexFunc(m.Attachments, func(f p.Attachment) bool { return f.ResourceID == id })
	if !fileID.MatchString(strings.TrimSuffix(id, posterSuffix)) || i < 0 {
		return cli.Reject()
	}
	var expired string
	for attempt := 0; attempt < 2; attempt++ {
		link, token, e := a.mediaSource(ctx, m.Profile, id, expired)
		if e != nil {
			return e
		}
		authFailed, e := a.streamMedia(ctx, link, token, m.Attachments[i].MimeType, path)
		if e == nil {
			return nil
		}
		a.mu.Lock()
		if a.team == m.Profile && a.files[id] == link {
			delete(a.files, id)
		}
		retry := authFailed && a.auth.Refresh != "" && a.team == m.Profile
		a.mu.Unlock()
		if !retry {
			return e
		}
		expired = token
	}
	return cli.Reject()
}

func isHTML(value string) bool {
	kind, _, _ := mime.ParseMediaType(value)
	return kind == "text/html" || kind == "application/xhtml+xml"
}

func (a *Adapter) streamMedia(ctx context.Context, link, token, expected, path string) (bool, error) {
	login := false
	client := http.Client{Transport: a.transport, Timeout: mediaTimeout, CheckRedirect: func(r *http.Request, via []*http.Request) error {
		r.Header.Del("Referer")
		r.Header.Del("Authorization")
		next := r.URL.String()
		if len(via) > 4 {
			return http.ErrUseLastResponse
		}
		if signedCDN(next) {
			return nil
		}
		if !slackURL(next) {
			login = strings.HasSuffix(strings.ToLower(r.URL.Hostname()), ".slack.com")
			return http.ErrUseLastResponse
		}
		// Never restore authorization after crossing into a signed CDN.
		if via[len(via)-1].Header.Get("Authorization") != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		return nil
	}}
	req, e := http.NewRequestWithContext(ctx, "GET", link, nil)
	if e != nil {
		return false, cli.Reject()
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, e := client.Do(req)
	if e != nil {
		return false, cli.Reject()
	}
	defer func() { _ = resp.Body.Close() }()
	const limit = maxFile
	if login || resp.StatusCode == 401 || resp.StatusCode == 403 || isHTML(resp.Header.Get("Content-Type")) && !isHTML(expected) {
		return true, cli.Reject()
	}
	if resp.StatusCode != 200 || resp.ContentLength > limit {
		return false, cli.Reject()
	}
	f, e := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if e != nil {
		return false, cli.Reject()
	}
	n, e := io.Copy(f, io.LimitReader(resp.Body, limit+1))
	if f.Close() != nil || e != nil || n > limit {
		_ = os.Remove(path)
		return false, cli.Reject()
	}
	return false, nil
}

const mediaTimeout = 20 * time.Minute

// countedFile reports how much of the file has left for Slack.
type countedFile struct {
	io.Reader
	ctx  context.Context
	sent int64
}

func (c *countedFile) Read(b []byte) (int, error) {
	n, e := c.Reader.Read(b)
	c.sent += int64(n)
	p.ReportTransfer(c.ctx, c.sent)
	return n, e
}

func uploadHint(code string) owner.Said {
	switch code {
	case "missing_scope":
		return noUpload
	case "file_upload_size_restricted", "file_too_large":
		return owner.Say("slack.upload_size", "This Slack workspace does not accept files of this size.")
	case "storage_limit_reached", "over_storage_limit":
		return owner.Say("slack.upload_storage", "This Slack workspace has no file storage left.")
	case "file_uploads_disabled", "file_uploads_except_images_disabled", "restricted_action", "method_not_supported_for_channel_type":
		return owner.Say("slack.upload_blocked", "This Slack workspace or channel does not allow file uploads.")
	case "blocked_file_type":
		return owner.Say("slack.upload_type", "This Slack workspace blocks files of this type.")
	case "not_in_channel", "channel_not_found", "is_archived":
		return noAccess
	case "ratelimited", "rate_limited":
		return p.SlowDown
	}
	return owner.Say("slack.upload_failed", "The upload to Slack failed. Nothing was sent.")
}

func (a *Adapter) upload(ctx context.Context, o p.Outbound) (p.Delivery, error) {
	a.apiError = ""
	rejected := p.Delivery{State: p.DeliveryRejected}
	rejected.Explain(uploadHint(""))
	file, e := os.Open(o.FilePath)
	if e != nil {
		return rejected, cli.Reject()
	}
	defer func() { _ = file.Close() }()
	stat, e := file.Stat()
	if e != nil || !stat.Mode().IsRegular() || stat.Size() < 1 || stat.Size() > maxFile {
		return rejected, cli.Reject()
	}
	name := filepath.Base(o.FilePath)
	var ticket struct {
		URL string `json:"upload_url"`
		ID  string `json:"file_id"`
	}
	if a.apiLocked(ctx, "files.getUploadURLExternal", object{"filename": name, "length": stat.Size()}, &ticket) != nil || !slackURL(ticket.URL) || !fileID.MatchString(ticket.ID) {
		rejected.Explain(uploadHint(a.apiError))
		return rejected, cli.Reject()
	}
	// The upload URL is pre-authorized. No workspace bearer goes to the upload service.
	req, e := http.NewRequestWithContext(ctx, "POST", ticket.URL, &countedFile{Reader: io.NewSectionReader(file, 0, stat.Size()), ctx: ctx})
	if e != nil {
		return rejected, cli.Reject()
	}
	// A refused dial to an automatic system proxy can safely fall back to
	// a direct connection. Replay from the same open file, never a new path.
	req.GetBody = func() (io.ReadCloser, error) {
		return io.NopCloser(&countedFile{Reader: io.NewSectionReader(file, 0, stat.Size()), ctx: ctx}), nil
	}
	req.ContentLength = stat.Size()
	req.Header.Set("Content-Type", "application/octet-stream")
	// ctx bounds the upload.
	client := http.Client{Transport: a.transport, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	generation := a.generation
	a.mu.Unlock()
	resp, e := client.Do(req)
	a.mu.Lock()
	if e != nil {
		return rejected, cli.Reject()
	}
	_ = resp.Body.Close()
	if a.generation != generation || resp.StatusCode != 200 {
		return rejected, cli.Reject()
	}
	params := object{"channel_id": o.Source.ConversationID, "files": []object{{"id": ticket.ID, "title": name}}}
	if comment, ok := slackOutboundText(o); ok && strings.TrimSpace(comment) != "" {
		params["initial_comment"] = comment
	}
	if o.Thread {
		params["thread_ts"] = first(o.Original.ThreadID, o.Original.OpenMessageID)
	}
	var done struct{ Files []fileInfo }
	receipt := p.SendReceipt{Profile: o.Source.Profile, ConversationID: o.Source.ConversationID, FileID: ticket.ID}
	if ctx, e = p.CommitTransfer(ctx); e != nil {
		return rejected, cli.Reject()
	}
	if e := a.apiLocked(ctx, "files.completeUploadExternal", params, &done); e != nil {
		if p.IsUnknownMutation(e) {
			return p.Delivery{Receipt: receipt}, e
		}
		rejected.Explain(uploadHint(a.apiError))
		return rejected, e
	}
	if len(done.Files) != 1 || done.Files[0].ID != ticket.ID {
		return p.Delivery{Receipt: receipt}, cli.Unknown()
	}
	a.attachment(done.Files[0])
	// Slack returns a file ID, not a message timestamp. The history echo will
	// bind its timestamp to this operation before allowing recall or reactions.
	return p.Delivery{State: p.DeliveryConfirmed, Receipt: receipt}, nil
}
