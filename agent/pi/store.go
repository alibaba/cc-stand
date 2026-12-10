package pi

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	agentruntime "github.com/alibaba/cc-stand/agent/runtime"
)

const (
	maxTranscriptCandidates = 256
	maxTranscriptHeader     = 64 * 1024
)

type sessionConfig struct {
	workDir      string
	sessionRoot  string
	command      string
	extraArgs    []string
	model        string
	thinking     string
	systemPrompt string
	role         string
	env          []string

	startOwned   ownedStarter
	startDirect  ownedStarter
	leakRegistry interface {
		Record(agentruntime.ProcessLeak)
	}
	closeGrace    time.Duration
	closeKillWait time.Duration
	closeReadWait time.Duration
}

type sessionIdentity struct {
	cwd       string
	partition string
	id        string
	file      string
	resume    bool
}

func (c sessionConfig) identity() (string, string, error) {
	abs, err := filepath.Abs(c.workDir)
	if err != nil {
		return "", "", errors.New("pi: work directory cannot be resolved")
	}
	canonical, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", "", errors.New("pi: work directory is unavailable")
	}
	info, err := os.Stat(canonical)
	if err != nil || !info.IsDir() {
		return "", "", errors.New("pi: work directory is not a directory")
	}
	root, err := filepath.Abs(c.sessionRoot)
	if err != nil {
		return "", "", errors.New("pi: session storage root cannot be resolved")
	}
	return canonical, partitionFor(root, canonical), nil
}

func prepareIdentity(cfg sessionConfig, requestedID string) (sessionIdentity, error) {
	cwd, partition, err := cfg.identity()
	if err != nil {
		return sessionIdentity{}, err
	}
	if err := makePrivateDir(filepath.Dir(partition)); err != nil {
		return sessionIdentity{}, errors.New("pi: private session storage is unavailable")
	}
	if err := makePrivateDir(partition); err != nil {
		return sessionIdentity{}, errors.New("pi: private session storage is unavailable")
	}
	identity := sessionIdentity{cwd: cwd, partition: partition, id: requestedID}
	if requestedID != "" {
		path, err := locateTranscript(partition, cwd, requestedID)
		if err != nil {
			return sessionIdentity{}, err
		}
		identity.file, identity.resume = path, true
		return identity, nil
	}
	identity.id, err = randomID()
	if err != nil {
		return sessionIdentity{}, err
	}
	identity.file = filepath.Join(partition, identity.id+".jsonl")
	return identity, nil
}

func makePrivateDir(path string) error {
	abs, err := filepath.Abs(path)
	if err != nil {
		return err
	}
	anchor := privatePathAnchor(abs)
	relative, err := filepath.Rel(anchor, abs)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return errors.New("private directory is outside its trusted anchor")
	}
	if relative == "." {
		info, err := os.Lstat(abs)
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("not a private directory")
		}
		return os.Chmod(abs, 0o700)
	}
	root, err := os.OpenRoot(anchor)
	if err != nil {
		return err
	}
	defer root.Close()
	current := ""
	for _, component := range strings.Split(relative, string(filepath.Separator)) {
		if component == "" || component == "." || component == ".." {
			return errors.New("invalid private directory component")
		}
		current = filepath.Join(current, component)
		info, err := root.Lstat(current)
		if errors.Is(err, os.ErrNotExist) {
			if err := root.Mkdir(current, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
				return err
			}
			info, err = root.Lstat(current)
		}
		if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
			return errors.New("not a private directory")
		}
	}
	return os.Chmod(abs, 0o700)
}

// System temp, home and the process CWD are trusted anchors. Checking below an
// anchor rejects user-controlled symlink parents without rejecting legitimate
// platform aliases above it (for example /var on macOS).
func privatePathAnchor(path string) string {
	candidates := []string{os.TempDir()}
	if home, err := os.UserHomeDir(); err == nil {
		candidates = append(candidates, home)
	}
	if cwd, err := os.Getwd(); err == nil {
		candidates = append(candidates, cwd)
	}
	anchor := string(filepath.Separator)
	if volume := filepath.VolumeName(path); volume != "" {
		anchor = volume + string(filepath.Separator)
	}
	for _, candidate := range candidates {
		abs, err := filepath.Abs(candidate)
		if err != nil {
			continue
		}
		relative, err := filepath.Rel(abs, path)
		if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
			continue
		}
		if info, err := os.Stat(abs); err == nil && info.IsDir() && len(abs) > len(anchor) {
			anchor = abs
		}
	}
	return anchor
}

func locateTranscript(partition, canonicalCWD, id string) (string, error) {
	if id == "" || strings.ContainsAny(id, "/\\\x00") || id == "." || id == ".." {
		return "", errors.New("pi: invalid native session ID")
	}
	dir, err := os.Open(partition)
	if err != nil {
		return "", errors.New("pi: native session transcript is unavailable")
	}
	defer dir.Close()
	entries, err := dir.ReadDir(maxTranscriptCandidates + 1)
	if err != nil && !errors.Is(err, io.EOF) {
		return "", errors.New("pi: native session transcript lookup failed")
	}
	if len(entries) > maxTranscriptCandidates {
		return "", errors.New("pi: native session transcript lookup exceeded its candidate bound")
	}
	suffix := "_" + id + ".jsonl"
	directName := id + ".jsonl"
	var matches []string
	for _, entry := range entries {
		name := entry.Name()
		if name != directName && !strings.HasSuffix(name, suffix) {
			continue
		}
		path := filepath.Join(partition, name)
		info, err := os.Lstat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
			return "", errors.New("pi: native session transcript is not a regular private file")
		}
		matches = append(matches, path)
	}
	if len(matches) != 1 {
		return "", errors.New("pi: native session resume requires exactly one verified transcript")
	}
	if err := verifyTranscriptForCWD(matches[0], canonicalCWD, id); err != nil {
		return "", err
	}
	return matches[0], nil
}

func verifyTranscriptForCWD(path, canonicalCWD, expectedID string) error {
	data, err := os.Open(path)
	if err != nil {
		return errors.New("pi: native session transcript cannot be read")
	}
	defer data.Close()
	line, err := bufio.NewReader(io.LimitReader(data, maxTranscriptHeader+1)).ReadBytes('\n')
	if len(line) == 0 || len(line) > maxTranscriptHeader || (err != nil && !errors.Is(err, io.EOF)) {
		return errors.New("pi: native session transcript header is invalid")
	}
	var header struct {
		Type string `json:"type"`
		ID   string `json:"id"`
		CWD  string `json:"cwd"`
	}
	if json.Unmarshal(line, &header) != nil || header.Type != "session" || header.ID != expectedID {
		return errors.New("pi: native session transcript identity mismatch")
	}
	cwd, err := filepath.Abs(header.CWD)
	if err != nil {
		return errors.New("pi: native session transcript working directory is invalid")
	}
	if resolved, resolveErr := filepath.EvalSymlinks(cwd); resolveErr == nil {
		cwd = resolved
	}
	if filepath.Clean(cwd) != filepath.Clean(canonicalCWD) {
		return errors.New("pi: native session transcript belongs to another working directory")
	}
	return nil
}

func writePrivateFile(path string, data []byte) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create: %w", err)
	}
	ok := false
	defer func() {
		_ = file.Close()
		if !ok {
			_ = os.Remove(path)
		}
	}()
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	ok = true
	return nil
}
