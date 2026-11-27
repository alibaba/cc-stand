package bridge

import (
	"fmt"
	"strings"
)

func replyStdinExample(goos, pilot, args, itemID, body string, prefixArgs ...string) string {
	args = strings.TrimSpace(args)
	commandArgs := args
	if commandArgs != "" {
		commandArgs += " "
	}
	command := strings.TrimSpace(fmt.Sprintf("%s reply %s-stdin %s", shellCommandPrefix(goos, pilot, prefixArgs...), commandArgs, itemID))
	if goos != "windows" {
		return fmt.Sprintf("cat <<'EOF' | %s\n%s\nEOF", command, body)
	}

	replyArgs := []string{"reply"}
	replyArgs = append(replyArgs, strings.Fields(args)...)
	replyArgs = append(replyArgs, "-stdin")
	if strings.TrimSpace(itemID) != "" {
		replyArgs = append(replyArgs, itemID)
	}
	quotedArgs := make([]string, 0, len(prefixArgs)+len(replyArgs))
	for _, arg := range prefixArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(windowsCommandArgument(arg)))
	}
	for _, arg := range replyArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(arg))
	}
	return fmt.Sprintf(`$replyFile = Join-Path $env:TEMP ('cc-stand-reply-' + $PID + '.txt')
$replyArgs = @(%s)
try {
  Set-Content -LiteralPath $replyFile -Value '%s' -Encoding UTF8 -NoNewline
  $replyProcess = Start-Process -FilePath %s -ArgumentList $replyArgs -RedirectStandardInput $replyFile -NoNewWindow -Wait -PassThru
  if ($replyProcess.ExitCode -ne 0) {
    throw "cc-stand reply failed with exit code $($replyProcess.ExitCode)"
  }
} finally {
  Remove-Item -LiteralPath $replyFile -Force -ErrorAction SilentlyContinue
}`, strings.Join(quotedArgs, ", "), strings.ReplaceAll(body, "'", "''"), powershellSingleQuoted(pilot))
}

func actStdinExample(goos, pilot, itemID, body string, prefixArgs ...string) string {
	command := strings.TrimSpace(fmt.Sprintf("%s act -stdin %s", shellCommandPrefix(goos, pilot, prefixArgs...), itemID))
	if goos != "windows" {
		return fmt.Sprintf("cat <<'EOF' | %s\n%s\nEOF", command, body)
	}

	actArgs := []string{"act", "-stdin"}
	if strings.TrimSpace(itemID) != "" {
		actArgs = append(actArgs, itemID)
	}
	quotedArgs := make([]string, 0, len(prefixArgs)+len(actArgs))
	for _, arg := range prefixArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(windowsCommandArgument(arg)))
	}
	for _, arg := range actArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(arg))
	}
	return fmt.Sprintf(`$actFile = Join-Path $env:TEMP ('cc-stand-act-' + $PID + '.json')
$actArgs = @(%s)
try {
  Set-Content -LiteralPath $actFile -Value '%s' -Encoding UTF8 -NoNewline
  $actProcess = Start-Process -FilePath %s -ArgumentList $actArgs -RedirectStandardInput $actFile -NoNewWindow -Wait -PassThru
  if ($actProcess.ExitCode -ne 0) {
    throw "cc-stand act failed with exit code $($actProcess.ExitCode)"
  }
} finally {
  Remove-Item -LiteralPath $actFile -Force -ErrorAction SilentlyContinue
}`, strings.Join(quotedArgs, ", "), strings.ReplaceAll(body, "'", "''"), powershellSingleQuoted(pilot))
}

func missionStdinExample(goos, pilot, subcommand, body string, prefixArgs ...string) string {
	command := strings.TrimSpace(fmt.Sprintf("%s mission %s -stdin", shellCommandPrefix(goos, pilot, prefixArgs...), subcommand))
	if goos != "windows" {
		return fmt.Sprintf("cat <<'EOF' | %s\n%s\nEOF", command, body)
	}

	missionArgs := []string{"mission", subcommand, "-stdin"}
	quotedArgs := make([]string, 0, len(prefixArgs)+len(missionArgs))
	for _, arg := range prefixArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(windowsCommandArgument(arg)))
	}
	for _, arg := range missionArgs {
		quotedArgs = append(quotedArgs, powershellSingleQuoted(arg))
	}
	return fmt.Sprintf(`$missionFile = Join-Path $env:TEMP ('cc-stand-mission-' + $PID + '.json')
$missionArgs = @(%s)
try {
  Set-Content -LiteralPath $missionFile -Value '%s' -Encoding UTF8 -NoNewline
  $missionProcess = Start-Process -FilePath %s -ArgumentList $missionArgs -RedirectStandardInput $missionFile -NoNewWindow -Wait -PassThru
  if ($missionProcess.ExitCode -ne 0) {
    throw "cc-stand mission failed with exit code $($missionProcess.ExitCode)"
  }
} finally {
  Remove-Item -LiteralPath $missionFile -Force -ErrorAction SilentlyContinue
}`, strings.Join(quotedArgs, ", "), strings.ReplaceAll(body, "'", "''"), powershellSingleQuoted(pilot))
}

// handoffIDExample renders the peer-handoff identity command with the same
// subscription binding every other Proxy example carries. The editable preset
// Markdown keeps the bare command because the prefix is a property of the agent
// transport, not of the operator's rules; the compiled prompt is the only place
// that knows it. Placeholders stay quoted so a copied line cannot turn `<标题>`
// into a shell redirection.
func handoffIDExample(goos, pilot string) string {
	if goos == "windows" {
		return fmt.Sprintf("%s handoff-id --title %s --description %s --json",
			pilot, powershellSingleQuoted("<标题>"), powershellSingleQuoted("<内容>"))
	}
	return fmt.Sprintf("%s handoff-id --title '<标题>' --description '<内容>' --json", pilot)
}

func powershellSingleQuoted(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "''") + "'"
}

// Keep the executable separate from prefix arguments: PowerShell Start-Process
// treats FilePath and ArgumentList differently from a shell command string.
func shellCommandPrefix(goos, binary string, args ...string) string {
	if goos == "windows" {
		parts := []string{"&", powershellSingleQuoted(binary)}
		for _, arg := range args {
			parts = append(parts, powershellSingleQuoted(arg))
		}
		return strings.Join(parts, " ")
	}
	parts := []string{shellWord(binary)}
	for _, arg := range args {
		parts = append(parts, shellWord(arg))
	}
	return strings.Join(parts, " ")
}

func shellWord(value string) string {
	if value != "" && strings.IndexFunc(value, func(r rune) bool {
		return !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("/_-.:", r))
	}) < 0 {
		return value
	}
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

func windowsCommandArgument(value string) string {
	if !strings.ContainsAny(value, " \t\"") {
		return value
	}
	var out strings.Builder
	out.WriteByte('"')
	slashes := 0
	for _, r := range value {
		if r == '\\' {
			slashes++
			continue
		}
		if r == '"' {
			out.WriteString(strings.Repeat("\\", slashes*2+1))
		} else {
			out.WriteString(strings.Repeat("\\", slashes))
		}
		out.WriteRune(r)
		slashes = 0
	}
	out.WriteString(strings.Repeat("\\", slashes*2))
	out.WriteByte('"')
	return out.String()
}
