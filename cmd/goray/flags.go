package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/yanulabs/goray/internal/index"
)

type usageError struct {
	message string
}

func (e *usageError) Error() string { return e.message }

func usagef(format string, args ...any) error {
	return &usageError{message: fmt.Sprintf(format, args...)}
}

// commandContext cancels a command after timeout. A zero or negative timeout
// disables the deadline and leaves cancellation to the caller.
func commandContext(parent context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		return context.WithCancel(parent)
	}
	return context.WithTimeout(parent, timeout)
}

// quietFlagSet keeps the standard library parser from writing its own usage
// text; goray prints aligned help and concise errors itself.
func quietFlagSet(fs *flag.FlagSet) {
	fs.SetOutput(io.Discard)
	fs.Usage = func() {}
}

// parseFlagSet reorders flags around positional arguments, then parses them.
// Go's flag package stops at the first positional, which makes commands like
// "goray export html . -o report.html" surprising.
func parseFlagSet(fs *flag.FlagSet, args []string) ([]string, error) {
	normalized, err := normalizeArgs(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, flag.ErrHelp
		}
		return nil, err
	}
	if err := fs.Parse(normalized); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, flag.ErrHelp
		}
		return nil, usagef("%s", err)
	}
	return fs.Args(), nil
}

func normalizeArgs(fs *flag.FlagSet, args []string) ([]string, error) {
	bools := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		bools[f.Name] = isBoolFlag(f)
	})

	flags := make([]string, 0, len(args))
	positionals := make([]string, 0, len(args))
	endOfFlags := false
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if endOfFlags {
			positionals = append(positionals, arg)
			continue
		}
		if arg == "--" {
			endOfFlags = true
			continue
		}
		if arg == "-" || !strings.HasPrefix(arg, "-") {
			positionals = append(positionals, arg)
			continue
		}
		name, inlineValue := splitFlagToken(arg)
		if name == "h" || name == "help" {
			return nil, flag.ErrHelp
		}
		isBool, known := bools[name]
		if !known {
			return nil, usagef("unknown flag %q", arg)
		}
		flags = append(flags, arg)
		if isBool || inlineValue {
			continue
		}
		if i+1 >= len(args) {
			return nil, usagef("flag needs an argument: %s", arg)
		}
		i++
		flags = append(flags, args[i])
	}

	out := make([]string, 0, len(flags)+1+len(positionals))
	out = append(out, flags...)
	out = append(out, "--")
	out = append(out, positionals...)
	return out, nil
}

func splitFlagToken(arg string) (name string, inlineValue bool) {
	token := strings.TrimPrefix(arg, "-")
	token = strings.TrimPrefix(token, "-")
	if i := strings.IndexByte(token, '='); i >= 0 {
		return token[:i], true
	}
	return token, false
}

func isHelpFlagToken(arg string) bool {
	if arg == "-" || arg == "--" || !strings.HasPrefix(arg, "-") {
		return false
	}
	name, _ := splitFlagToken(arg)
	return name == "h" || name == "help"
}

func isBoolFlag(f *flag.Flag) bool {
	type boolFlag interface {
		IsBoolFlag() bool
	}
	value, ok := f.Value.(boolFlag)
	return ok && value.IsBoolFlag()
}

// indexFlagValues selects which shared indexing flags a command binds. Nil
// pointers skip flags that do not apply to that command.
type indexFlagValues struct {
	tags      *string
	goos      *string
	goarch    *string
	workspace *bool
	timeout   *time.Duration
	partial   *bool
}

type indexFlagConfig struct {
	timeoutDefault time.Duration
	partialDefault bool
	goosUsage      string
	goarchUsage    string
	workspaceUsage string
	timeoutUsage   string
	partialUsage   string
}

func bindIndexFlags(fs *flag.FlagSet, vals indexFlagValues, cfg indexFlagConfig) {
	if vals.tags != nil {
		fs.StringVar(vals.tags, "tags", "", "Go build tags (comma- or space-separated)")
	}
	if vals.goos != nil {
		fs.StringVar(vals.goos, "goos", os.Getenv("GORAY_GOOS"), usageOr(cfg.goosUsage, "target GOOS for indexing (default: host; env GORAY_GOOS)"))
	}
	if vals.goarch != nil {
		fs.StringVar(vals.goarch, "goarch", os.Getenv("GORAY_GOARCH"), usageOr(cfg.goarchUsage, "target GOARCH for indexing (default: host; env GORAY_GOARCH)"))
	}
	if vals.workspace != nil {
		fs.BoolVar(vals.workspace, "workspace", false, usageOr(cfg.workspaceUsage, "index all modules in the active go.work"))
	}
	if vals.timeout != nil {
		fs.DurationVar(vals.timeout, "timeout", cfg.timeoutDefault, usageOr(cfg.timeoutUsage, "indexing timeout (0 disables)"))
	}
	if vals.partial != nil {
		fs.BoolVar(vals.partial, "partial", cfg.partialDefault, usageOr(cfg.partialUsage, "index packages that load instead of failing on broken packages"))
	}
}

func bindOutputFlag(fs *flag.FlagSet, dst *string, usage string) {
	usage = usageOr(usage, "output file")
	fs.StringVar(dst, "o", "", usage)
	fs.StringVar(dst, "out", "", usage)
}

func usageOr(value, fallback string) string {
	if value != "" {
		return value
	}
	return fallback
}

// buildTags normalizes an explicit --tags value, falling back to
// GORAY_BUILD_TAGS. Empty input yields no tags.
func buildTags(flagValue string) []string {
	if strings.TrimSpace(flagValue) == "" {
		flagValue = os.Getenv("GORAY_BUILD_TAGS")
	}
	return index.NormalizeTags([]string{flagValue})
}

// coverProfileList normalizes one optional cover profile path.
func coverProfileList(value string) []string {
	value = strings.TrimSpace(value)
	if value == "" {
		return nil
	}
	return []string{value}
}

func envInt(key string, fallback int) int {
	value := os.Getenv(key)
	if value == "" {
		return fallback
	}
	parsed, err := strconv.Atoi(value)
	if err != nil {
		return fallback
	}
	return parsed
}

func envBool(key string) bool {
	value := strings.TrimSpace(strings.ToLower(os.Getenv(key)))
	switch value {
	case "1", "true", "yes", "on":
		return true
	case "0", "false", "no", "off":
		return false
	default:
		return false
	}
}

func singlePath(args []string, command string) (string, error) {
	if len(args) > 1 {
		return "", usagef("unexpected argument %q: %s accepts at most one path", args[1], command)
	}
	if len(args) == 1 {
		return args[0], nil
	}
	return ".", nil
}
