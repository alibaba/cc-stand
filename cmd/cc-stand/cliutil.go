package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

// fatalErr prints err to stderr and exits non-zero. Used by the headless CLI
// verbs so a server/connection failure surfaces a clean one-line message
// instead of a panic or log.Fatal stack noise.
func fatalErr(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// cliHelpToken reports whether arg is a help request the standard flag
// package accepts (-h, --h, -help, --help).
func cliHelpToken(arg string) bool {
	switch arg {
	case "-h", "--h", "-help", "--help":
		return true
	default:
		return false
	}
}

// argsRequestHelp reports whether args asks for help before a "--" terminator.
func argsRequestHelp(args []string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		if cliHelpToken(arg) {
			return true
		}
	}
	return false
}

// flagHelpRequested reports a ContinueOnError help request. Usage is already
// on the FlagSet writer unless that writer is io.Discard; discarded usage is
// reprinted on stderr. Callers must then exit 0 without running the verb.
func flagHelpRequested(fs *flag.FlagSet, err error) bool {
	if err == nil || !errors.Is(err, flag.ErrHelp) {
		return false
	}
	if fs.Output() == io.Discard {
		fs.SetOutput(os.Stderr)
		fs.Usage()
	}
	return true
}

// parseContinue parses args. helped is true when the caller should return
// success immediately. Other parse errors are unchanged.
func parseContinue(fs *flag.FlagSet, args []string) (helped bool, err error) {
	err = fs.Parse(args)
	if flagHelpRequested(fs, err) {
		return true, nil
	}
	return false, err
}

// parseCLIArgs parses args with GNU-style permutation so flags placed after a
// positional argument are still honored.
//
// Go's flag package stops at the first non-flag token, which silently turned a
// trailing flag into an ignored positional argument: `subs show <id> --json`
// printed YAML with no warning and scripts downstream failed on the wrong
// format. Permuting keeps the documented `<id> [flags]` shape working in both
// orders, and unknown flags still fail loudly instead of being dropped.
//
// Only use this for verbs whose positional arguments are identifiers. Verbs
// that accept free text (for example `subs proactive <id> <text…>`) must keep
// plain fs.Parse so a message beginning with "-" is not mistaken for a flag.
func parseCLIArgs(fs *flag.FlagSet, args []string) error {
	flags, positional, err := splitCLIArgs(fs, args)
	if err != nil {
		return err
	}
	return fs.Parse(append(flags, positional...))
}

// mustParseCLIArgs is the call-site form for verbs built with flag.ExitOnError.
//
// It must not be replaced by `_ = parseCLIArgs(...)`: when the argument split
// itself fails, fs.Parse never runs, so every flag silently keeps its default
// and the verb executes with the wrong arguments. Discarding that error turned
// `inbox list -help` into an unfiltered listing against the live server — the
// exact silent-degradation class this helper exists to prevent.
func mustParseCLIArgs(fs *flag.FlagSet, args []string) {
	if err := parseCLIArgs(fs, args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			fs.Usage()
			os.Exit(0)
		}
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		fs.Usage()
		os.Exit(2)
	}
}

// splitCLIArgs separates flag tokens (with their values) from positional
// tokens without changing their relative meaning. A bare `--` terminator sends
// everything after it to the positional list untouched.
func splitCLIArgs(fs *flag.FlagSet, args []string) (flags, positional []string, err error) {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			return flags, append(positional, args[i+1:]...), nil
		}
		if len(arg) < 2 || arg[0] != '-' {
			positional = append(positional, arg)
			continue
		}
		name := strings.TrimLeft(arg, "-")
		if fs.Lookup(name) == nil && (name == "h" || name == "help") {
			// Match stdlib flag: an unregistered -h/-help asks for usage, it is
			// not an undefined flag.
			return nil, nil, flag.ErrHelp
		}
		flags = append(flags, arg)
		if name == "" || strings.Contains(name, "=") || flagTakesNoValue(fs, name) {
			continue
		}
		if i+1 >= len(args) {
			return nil, nil, fmt.Errorf("flag needs an argument: %s", arg)
		}
		i++
		flags = append(flags, args[i])
	}
	return flags, positional, nil
}

// flagTakesNoValue reports whether the splitter must NOT consume the next token
// as this flag's value: a registered boolean flag, or any unregistered name.
//
// Unknown names are deliberately passed through value-less so fs.Parse can
// report them itself. That keeps the stdlib's accurate "flag provided but not
// defined: -jsonn" instead of a misleading "flag needs an argument", and stops
// an unknown flag from swallowing the positional that follows it.
func flagTakesNoValue(fs *flag.FlagSet, name string) bool {
	f := fs.Lookup(name)
	if f == nil {
		return true
	}
	if bf, ok := f.Value.(interface{ IsBoolFlag() bool }); ok {
		return bf.IsBoolFlag()
	}
	return false
}

// firstPositional returns the first non-flag argument, or "".
func firstPositional(args []string) string {
	for _, a := range args {
		if !strings.HasPrefix(a, "-") {
			return a
		}
	}
	return ""
}

// indent prefixes every line with two spaces for readable block output.
func indent(s string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i, l := range lines {
		lines[i] = "  " + l
	}
	return strings.Join(lines, "\n")
}
