package bridge

import (
	"html"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const agentImageMaxBytes = 20 << 20

var (
	agentImageInlineStart    = regexp.MustCompile(`!?\[(?:\\.|[^\]\\\r\n])*\]\([ \t]*`)
	agentImageReferenceLink  = regexp.MustCompile(`(?m)^[ \t]{0,3}\[[^\]\r\n]+\]:[ \t]*(?:<([^>\r\n]+)>|((?:\\.|[^\s\\])+))`)
	agentImageMarkdownEscape = regexp.MustCompile(`\\([[:punct:]])`)
)

// Local bytes are available only for references already in this round's Agent
// output, never from a client-provided path or an incoming message/tool payload.
func agentOutputImageReferenced(item *InboxItem, source string) bool {
	want, err := localAgentImagePath(source)
	if err != nil {
		return false
	}
	texts := []string{item.ReplyDraft, item.ExecutionResult}
	if item.Decision != nil {
		texts = append(texts, item.Decision.ReplyDraft)
	}
	for _, event := range item.Events {
		if event.Control == "" && event.ToolName == "" && (event.Role == "proxy" || event.Role == "execution") && (event.Type == "text" || event.Type == "result") {
			texts = append(texts, event.Content)
		}
	}
	for _, text := range texts {
		text = markdownWithoutCode(text)
		targets := markdownInlineImageTargets(text)
		for _, match := range agentImageReferenceLink.FindAllStringSubmatch(text, -1) {
			target := match[1]
			if target == "" {
				target = match[2]
			}
			targets = append(targets, target)
		}
		for _, target := range targets {
			target = agentImageMarkdownEscape.ReplaceAllString(target, "$1")
			if candidate, err := localAgentImagePath(target); err == nil && candidate == want {
				return true
			}
		}
	}
	return false
}

// Destinations may contain balanced parentheses or angle-quoted spaces. Require
// the closing link marker so an incomplete streamed image never grants a read.
func markdownInlineImageTargets(text string) []string {
	var targets []string
	for _, match := range agentImageInlineStart.FindAllStringIndex(text, -1) {
		rest := text[match[1]:]
		var target string
		if strings.HasPrefix(rest, "<") {
			end := strings.IndexByte(rest, '>')
			if end < 0 || strings.ContainsAny(rest[:end], "\r\n") {
				continue
			}
			target, rest = rest[1:end], rest[end+1:]
		} else {
			depth, end := 0, 0
			for end < len(rest) {
				ch := rest[end]
				if ch == '\\' && end+1 < len(rest) {
					end += 2
					continue
				}
				if ch == '(' {
					depth++
				}
				if ch == ')' {
					if depth == 0 {
						break
					}
					depth--
				}
				if strings.ContainsRune(" \t\r\n", rune(ch)) {
					break
				}
				end++
			}
			if depth != 0 || end == 0 {
				continue
			}
			target, rest = rest[:end], rest[end:]
		}
		rest = strings.TrimLeft(rest, " \t")
		if len(rest) > 0 && (rest[0] == '"' || rest[0] == '\'') {
			quote, end := rest[0], 1
			for end < len(rest) && rest[end] != quote {
				if rest[end] == '\\' && end+1 < len(rest) {
					end++
				}
				end++
			}
			if end == len(rest) {
				continue
			}
			rest = strings.TrimLeft(rest[end+1:], " \t")
		}
		if strings.HasPrefix(rest, ")") {
			targets = append(targets, target)
		}
	}
	return targets
}

func localAgentImagePath(source string) (string, error) {
	source = strings.TrimSpace(html.UnescapeString(source))
	if os.PathSeparator == '\\' {
		if decoded, err := url.PathUnescape(source); err == nil && filepath.IsAbs(decoded) {
			return filepath.Clean(decoded), nil
		}
	}
	u, err := url.Parse(source)
	if err != nil {
		return "", err
	}
	u.Scheme = strings.ToLower(u.Scheme)
	if u.Opaque != "" || (u.Scheme != "" && u.Scheme != "file") || (u.Host != "" && !(u.Scheme == "file" && u.Host == "localhost")) {
		return "", os.ErrPermission
	}
	if u.Path == "" {
		return "", os.ErrInvalid
	}
	path := u.Path
	if os.PathSeparator == '\\' && u.Scheme == "file" && len(path) > 3 && path[0] == '/' && path[2] == ':' {
		path = path[1:]
	}
	return filepath.Clean(path), nil
}

// Do not authorize paths that Markdown displays as literal code examples.
func markdownWithoutCode(text string) string {
	var out strings.Builder
	var fence byte
	var fenceLength int
	for _, line := range strings.Split(text, "\n") {
		trimmed := strings.TrimLeft(line, " ")
		if len(trimmed) > 0 && (trimmed[0] == '`' || trimmed[0] == '~') {
			count := 0
			for count < len(trimmed) && trimmed[count] == trimmed[0] {
				count++
			}
			if fence != 0 {
				if trimmed[0] == fence && count >= fenceLength && strings.TrimSpace(trimmed[count:]) == "" {
					fence = 0
				}
				continue
			}
			if count >= 3 {
				fence, fenceLength = trimmed[0], count
				continue
			}
		}
		if fence != 0 || strings.HasPrefix(line, "    ") || strings.HasPrefix(line, "\t") {
			continue
		}
		for len(line) > 0 {
			start := strings.IndexByte(line, '`')
			if start < 0 {
				out.WriteString(line)
				break
			}
			out.WriteString(line[:start])
			length := 1
			for start+length < len(line) && line[start+length] == '`' {
				length++
			}
			marker := line[start : start+length]
			rest := line[start+length:]
			end := strings.Index(rest, marker)
			if end < 0 {
				out.WriteString(line[start:])
				break
			}
			line = rest[end+length:]
		}
		out.WriteByte('\n')
	}
	return out.String()
}

func (s *Server) handleInboxRoute(w http.ResponseWriter, r *http.Request) {
	id, rest := splitAPIPath(r.URL.Path, "/api/inbox/")
	if rest == "image" {
		s.handleAgentImage(w, r, id)
		return
	}
	s.json(s.handleInboxByID)(w, r)
}

// Stand chat links are relative to the chat CC's workdir. A symlink can
// relocate that directory, so take the enclosing Stand root from the tree.
func (s *Server) agentImageWorkspace(item *InboxItem) (base, root string, err error) {
	if standID, chat := standChatScopeStand(item.SubscriptionID); chat {
		b, ok := s.engine.activeCCTakeover(item.SubscriptionID)
		ws := s.engine.ccWorkspace()
		if !ok || b.rule.ID != item.CCID || ws == nil {
			return "", "", os.ErrNotExist
		}
		root, err = ws.Abs(standID, "")
		return b.workDir, root, err
	}
	dir, err := filepath.Abs(s.proxyRuntimeWorkDir(item.SubscriptionID))
	return dir, dir, err
}

func (s *Server) handleAgentImage(w http.ResponseWriter, r *http.Request, itemID string) {
	w.Header().Set("Cache-Control", "private, no-store")
	if r.Method != http.MethodGet {
		http.Error(w, "GET only", http.StatusMethodNotAllowed)
		return
	}
	item := s.engine.store.ItemSnapshot(itemID)
	if item == nil {
		http.NotFound(w, r)
		return
	}
	source := r.URL.Query().Get("source")
	if source == "" || len(source) > 4096 {
		http.Error(w, "invalid image reference", http.StatusBadRequest)
		return
	}
	if !agentOutputImageReferenced(item, source) {
		http.Error(w, "image is not referenced by this Agent output", http.StatusForbidden)
		return
	}
	path, err := localAgentImagePath(source)
	if err != nil {
		http.Error(w, "invalid image reference", http.StatusBadRequest)
		return
	}
	if !filepath.IsAbs(path) {
		base, root, err := s.agentImageWorkspace(item)
		if err != nil {
			http.Error(w, "image workspace unavailable", http.StatusNotFound)
			return
		}
		path = filepath.Join(base, path)
		// Canonicalize both ends so symlinks cannot bypass the relative boundary.
		realRoot, rootErr := filepath.EvalSymlinks(root)
		realPath, pathErr := filepath.EvalSymlinks(path)
		if rootErr != nil || pathErr != nil {
			http.NotFound(w, r)
			return
		}
		rel, relErr := filepath.Rel(realRoot, realPath)
		if relErr != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
			http.Error(w, "image is outside the Agent workspace", http.StatusForbidden)
			return
		}
		path = realPath
	}
	info, err := os.Stat(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !info.Mode().IsRegular() {
		http.Error(w, "image is not a regular file", http.StatusBadRequest)
		return
	}
	file, err := os.Open(path)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	defer file.Close()
	info, err = file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		http.Error(w, "image is not a regular file", http.StatusBadRequest)
		return
	}
	if info.Size() == 0 || info.Size() > agentImageMaxBytes {
		http.Error(w, "image exceeds display limit", http.StatusRequestEntityTooLarge)
		return
	}
	var header [512]byte
	n, err := file.Read(header[:])
	if err != nil && err != io.EOF {
		http.Error(w, "image unavailable", http.StatusNotFound)
		return
	}
	mime := http.DetectContentType(header[:n])
	switch mime {
	case "image/png", "image/jpeg", "image/gif", "image/webp":
	default:
		http.Error(w, "unsupported image type", http.StatusUnsupportedMediaType)
		return
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		http.Error(w, "image unavailable", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", mime)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	http.ServeContent(w, r, filepath.Base(path), info.ModTime(), file)
}
