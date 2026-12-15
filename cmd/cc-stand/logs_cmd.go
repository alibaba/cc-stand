package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
)

const maxLogReadBytes int64 = 1 << 20

type logEntry struct {
	Source string `json:"source"`
	Path   string `json:"path"`
	Line   string `json:"line"`
}

func runLogs(args []string) {
	fs := flag.NewFlagSet("logs", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	lines := fs.Int("lines", 120, "number of lines to show")
	source := fs.String("source", "auto", "log source: auto, launchd, data")
	grep := fs.String("grep", "", "only show lines containing this text")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	_ = fs.Parse(args)
	if *lines <= 0 {
		*lines = 120
	}
	if *lines > 1000 {
		*lines = 1000
	}
	cfg, err := dingconfig.Ensure(*configPath)
	if err != nil {
		fatalErr(err)
	}
	files := logCandidates(cfg.Runtime.DataDir, *source)
	entries := collectLogEntries(files, *lines, *grep)
	if *asJSON {
		printJSON(entries)
		return
	}
	if len(entries) == 0 {
		fmt.Println("no cc-stand logs found")
		return
	}
	lastSource := ""
	for _, e := range entries {
		if e.Source != lastSource {
			if lastSource != "" {
				fmt.Println()
			}
			fmt.Printf("== %s: %s ==\n", e.Source, e.Path)
			lastSource = e.Source
		}
		fmt.Println(e.Line)
	}
}

func logCandidates(dataDir, source string) []logEntry {
	var out []logEntry
	add := func(name, path string) {
		if strings.TrimSpace(path) != "" {
			out = append(out, logEntry{Source: name, Path: dingconfig.ExpandPath(path)})
		}
	}
	if source == "auto" || source == "data" {
		logDir := filepath.Join(dataDir, "logs")
		add("data", filepath.Join(logDir, "cc-stand.log"))
		add("data", filepath.Join(logDir, "server.log"))
		add("data", filepath.Join(logDir, "server.err"))
		add("data", filepath.Join(logDir, "daemon.log"))
		add("data", filepath.Join(logDir, "sidecar.log"))
	}
	if source == "auto" || source == "launchd" {
		if home, err := os.UserHomeDir(); err == nil {
			add("launchd", filepath.Join(home, "Library", "Logs", "cc-stand.log"))
		}
	}
	return out
}

func collectLogEntries(files []logEntry, limit int, grep string) []logEntry {
	var entries []logEntry
	for _, f := range files {
		lines, err := readRecentLines(f.Path, limit)
		if err != nil {
			continue
		}
		for _, line := range lines {
			line = redactLogLine(line)
			if grep != "" && !strings.Contains(line, grep) {
				continue
			}
			entries = append(entries, logEntry{Source: f.Source, Path: f.Path, Line: line})
		}
	}
	if len(entries) > limit {
		entries = entries[len(entries)-limit:]
	}
	return entries
}

func readRecentLines(path string, limit int) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	offset := info.Size() - maxLogReadBytes
	if offset < 0 {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, err
	}
	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var lines []string
	for scanner.Scan() {
		lines = append(lines, scanner.Text())
		if len(lines) > limit {
			lines = lines[len(lines)-limit:]
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return lines, nil
}

func redactLogLine(line string) string {
	replacers := []string{"token", "secret", "cookie", "authorization", "password"}
	fields := strings.Fields(line)
	for i, f := range fields {
		lower := strings.ToLower(f)
		for _, key := range replacers {
			if strings.Contains(lower, key+"=") || strings.Contains(lower, key+":") {
				fields[i] = key + "=<redacted>"
				break
			}
		}
	}
	if len(fields) == 0 {
		return line
	}
	return strings.Join(fields, " ")
}
