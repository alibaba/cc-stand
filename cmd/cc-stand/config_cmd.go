package main

import (
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/alibaba/cc-stand/dingconfig"
	"gopkg.in/yaml.v3"
)

// runConfig implements `cc-stand config [verb]` for viewing and editing the
// live config of a running server without the web console.
func runConfig(args []string) {
	verb := "show"
	rest := args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		verb, rest = args[0], args[1:]
	}
	switch verb {
	case "show", "get":
		configShow(rest)
	case "edit":
		configEdit(rest)
	case "path":
		fmt.Println(dingconfig.DefaultPath())
	default:
		fmt.Fprintf(os.Stderr, "unknown config verb %q\n", verb)
		fmt.Fprintln(os.Stderr, "usage: cc-stand config [show|edit|path] [--json]")
		os.Exit(2)
	}
}

func configShow(args []string) {
	fs := flag.NewFlagSet("config show", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	asJSON := fs.Bool("json", false, "emit raw JSON")
	mustParseCLIArgs(fs, args)

	var cfg dingconfig.Config
	if err := apiGet(*configPath, "/api/config", &cfg); err != nil {
		fatalErr(err)
	}
	if *asJSON {
		printJSON(cfg)
		return
	}
	data, err := yaml.Marshal(&cfg)
	if err != nil {
		fatalErr(err)
	}
	fmt.Print(string(data))
}

// configEdit fetches the live config, opens it as YAML in $EDITOR, and PUTs the
// edited document back. Validation happens server-side; on a validation error
// the edited file is preserved so the user can retry.
//
// The whole-document PUT is guarded by a strong ETag: the server rejects a
// write without If-Match (428) and a stale one (409). This verb therefore
// carries the ETag from its own GET, and on a conflict re-opens the editor on
// the latest committed config instead of silently replaying a stale document.
func configEdit(args []string) {
	fs := flag.NewFlagSet("config edit", flag.ExitOnError)
	configPath := fs.String("config", dingconfig.DefaultPath(), "config path")
	mustParseCLIArgs(fs, args)

	for attempt := 0; ; attempt++ {
		var cfg dingconfig.Config
		etag, err := apiGetWithETag(*configPath, "/api/config", &cfg)
		if err != nil {
			fatalErr(withBuildPairingHint(err))
		}
		edited, changed, savedPath, err := editConfigDocument(cfg)
		if err != nil {
			fatalErr(err)
		}
		if !changed {
			fmt.Println("no changes")
			return
		}
		next, err := parseEditedConfig(edited)
		if err != nil {
			saved := saveRejectedConfig(edited, savedPath)
			fatalErr(fmt.Errorf("%w%s", err, rejectedConfigNote(saved)))
		}
		err = apiRequestWithHeaders(*configPath, http.MethodPut, "/api/config", next, nil, configIfMatchHeaders(etag))
		if err == nil {
			_ = os.Remove(savedPath)
			fmt.Println("config updated")
			return
		}
		saved := saveRejectedConfig(edited, savedPath)
		if isConfigWriteConflict(err) && attempt < configEditConflictRetries {
			fmt.Fprintf(os.Stderr,
				"配置已被其他客户端修改，本次编辑未保存。%s\n正在基于最新配置重新打开编辑器，请重新应用你的改动。\n", rejectedConfigNote(saved))
			continue
		}
		fatalErr(fmt.Errorf("%w%s", withBuildPairingHint(err), rejectedConfigNote(saved)))
	}
}

// configEditConflictRetries bounds the re-edit loop so a client that keeps
// losing the race cannot spin forever.
const configEditConflictRetries = 2

// configIfMatchHeaders builds the precondition header for a whole-document
// config write. An empty ETag (a server that does not advertise one) sends no
// header, which surfaces the server's own 428 rather than inventing a value.
func configIfMatchHeaders(etag string) map[string]string {
	etag = strings.TrimSpace(etag)
	if etag == "" {
		return nil
	}
	return map[string]string{"If-Match": etag}
}

// isConfigWriteConflict reports whether the server rejected the write because
// the submitted document was based on a stale config revision.
func isConfigWriteConflict(err error) bool {
	switch apiRequestStatus(err) {
	case http.StatusConflict, http.StatusPreconditionFailed:
		return true
	default:
		return false
	}
}

// withBuildPairingHint annotates protocol-level config write failures: a CLI
// that never sends If-Match against a server that requires it is the classic
// signature of a mismatched CLI/server build pair.
func withBuildPairingHint(err error) error {
	if err == nil {
		return nil
	}
	switch apiRequestStatus(err) {
	case http.StatusPreconditionRequired, http.StatusPreconditionFailed, http.StatusConflict:
		return fmt.Errorf("%w\nhint: 该错误通常意味着 CLI 与运行中的 server 构建不配对；运行 cc-stand doctor 检查构建一致性", err)
	default:
		return err
	}
}

// editConfigDocument renders cfg as YAML, opens it in $EDITOR, and returns the
// edited bytes plus whether they differ from what was shown. savedPath is the
// temp file kept on disk so a later failure can point the user at their work.
func editConfigDocument(cfg dingconfig.Config) (edited []byte, changed bool, savedPath string, err error) {
	original, err := yaml.Marshal(&cfg)
	if err != nil {
		return nil, false, "", err
	}
	tmp, err := os.CreateTemp("", "cc-stand-config-*.yaml")
	if err != nil {
		return nil, false, "", err
	}
	tmpPath := tmp.Name()
	if _, err := tmp.Write(original); err != nil {
		_ = tmp.Close()
		_ = os.Remove(tmpPath)
		return nil, false, "", err
	}
	_ = tmp.Close()
	defer func() {
		if err != nil {
			_ = os.Remove(tmpPath)
		}
	}()
	if err = openInEditor(tmpPath); err != nil {
		return nil, false, "", err
	}
	edited, err = os.ReadFile(tmpPath)
	if err != nil {
		return nil, false, "", err
	}
	if strings.TrimSpace(string(edited)) == strings.TrimSpace(string(original)) {
		_ = os.Remove(tmpPath)
		return nil, false, "", nil
	}
	return edited, true, tmpPath, nil
}

func parseEditedConfig(edited []byte) (*dingconfig.Config, error) {
	var next dingconfig.Config
	if err := yaml.Unmarshal(edited, &next); err != nil {
		return nil, fmt.Errorf("invalid YAML: %w", err)
	}
	return &next, nil
}

// saveRejectedConfig keeps the user's edited document at a stable path so a
// rejected write never silently discards it. savedPath (the editor temp file)
// is removed once the copy exists. It returns the path actually written, or ""
// when the copy failed and only the editor temp file remains.
func saveRejectedConfig(edited []byte, savedPath string) string {
	if len(edited) == 0 {
		return savedPath
	}
	rejected := rejectedConfigPath()
	if err := os.WriteFile(rejected, edited, 0o600); err != nil {
		return savedPath
	}
	if savedPath != "" && savedPath != rejected {
		_ = os.Remove(savedPath)
	}
	return rejected
}

// rejectedConfigNote renders the trailing "your edits were saved to …" hint.
func rejectedConfigNote(path string) string {
	if strings.TrimSpace(path) == "" {
		return ""
	}
	return "\nyour edits were saved to " + path
}

func rejectedConfigPath() string {
	return filepath.Join(os.TempDir(), "cc-stand-config-rejected.yaml")
}

func openInEditor(path string) error {
	editor := strings.TrimSpace(os.Getenv("VISUAL"))
	if editor == "" {
		editor = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if editor == "" {
		editor = "vi"
	}
	// Support editors configured with arguments, e.g. EDITOR="code --wait".
	parts := strings.Fields(editor)
	parts = append(parts, path)
	cmd := exec.Command(parts[0], parts[1:]...) //nolint:gosec
	cmd.Stdin = os.Stdin
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr
	return cmd.Run()
}
