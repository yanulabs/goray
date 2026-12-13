package tools

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/yanulabs/goray/internal/mcp"
	"github.com/yanulabs/goray/internal/render"
)

var commandTimeout = 3 * time.Minute

const maxCommandOutput = 64 * 1024

// run_tests timeout defaults: a caller may raise the per-call timeout up to
// the server-configured maximum (serve --run-tests-max-timeout).
const (
	defaultRunTestsTimeoutSeconds    = 180
	defaultRunTestsMaxTimeoutSeconds = 600
)

// cgoEnabledFunc reports whether the race detector can run in this
// environment. It is a variable so tests can stub the CGO_ENABLED=0 case
// without depending on the host toolchain.
var cgoEnabledFunc = func() bool {
	out, err := exec.Command("go", "env", "CGO_ENABLED").Output()
	return err == nil && strings.TrimSpace(string(out)) == "1"
}

func (t *toolset) runTests() mcp.Tool {
	return mcp.Tool{
		Name:        "run_tests",
		Annotations: execAnnotations(),
		Description: "Run 'go test -race -count=1' on one or more package patterns with bounded output. Forward the server's configured build tags. Optional race (default true; auto-disabled with a note when cgo is unavailable), timeout_seconds (default 180, bounded by the server policy), short, verbose, json, and coverprofile path.",
		Exclusive:   true,
		InputSchema: object(map[string]any{
			"packages":        propStringOrArray("Package pattern(s): a string, whitespace-separated patterns, or an array (default: ./...)"),
			"run":             propString("Optional -run regex"),
			"race":            propBool("Run with the race detector (default true; auto-disabled with a note when CGO is unavailable)"),
			"timeout_seconds": propIntMin("Optional timeout in seconds (default 180, maximum bounded by the server policy)", 1),
			"short":           propBool("Pass -short"),
			"verbose":         propBool("Pass -v"),
			"json":            propBool("Pass -json (output stays bounded text)"),
			"coverprofile":    propString("Optional coverage profile output path, passed as -coverprofile"),
		}),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			t := t.forCall(ctx)
			cmdArgs, timeout, note, err := testCommandArgs(args, t.src.Status().BuildTags, t.effectiveRunTestsMaxTimeoutSeconds())
			if err != nil {
				return err.Error(), true
			}
			out, failed := runCommandWithTimeout(ctx, t.src.Root(), "go", timeout, cmdArgs...)
			if note != "" {
				out = "NOTE: " + note + "\n" + out
			}
			return out, failed
		},
	}
}

func (t *toolset) runLint() mcp.Tool {
	return mcp.Tool{
		Name:        "run_lint",
		Annotations: execAnnotations(),
		Description: "Run 'golangci-lint run' (fallback: 'go vet') on one or more package patterns. Forward the server's configured build tags.",
		Exclusive:   true,
		InputSchema: object(map[string]any{
			"packages": propStringOrArray("Package pattern(s): a string, whitespace-separated patterns, or an array (default: ./...)"),
		}),
		Run: func(ctx context.Context, args map[string]any) (string, bool) {
			t := t.forCall(ctx)
			packages, err := commandPackages(args)
			if err != nil {
				return err.Error(), true
			}
			tags := t.src.Status().BuildTags
			if _, err := exec.LookPath("golangci-lint"); err == nil {
				cmdArgs := []string{"run"}
				if len(tags) > 0 {
					cmdArgs = append(cmdArgs, "--build-tags="+strings.Join(tags, ","))
				}
				cmdArgs = append(cmdArgs, packages...)
				return runCommand(ctx, t.src.Root(), "golangci-lint", cmdArgs...)
			}
			cmdArgs := []string{"vet"}
			if len(tags) > 0 {
				cmdArgs = append(cmdArgs, "-tags="+strings.Join(tags, ","))
			}
			cmdArgs = append(cmdArgs, packages...)
			return runCommand(ctx, t.src.Root(), "go", cmdArgs...)
		},
	}
}

// effectiveRunTestsMaxTimeoutSeconds returns the effective timeout_seconds
// bound for run_tests: the server policy value when configured, else the
// default.
func (t *toolset) effectiveRunTestsMaxTimeoutSeconds() int {
	if t.runTestsMaxTimeoutSeconds > 0 {
		return t.runTestsMaxTimeoutSeconds
	}
	return defaultRunTestsMaxTimeoutSeconds
}

// testCommandArgs builds the `go test` invocation for run_tests, validating
// every optional argument before anything runs. It returns the per-call
// timeout and a note when the race detector was auto-disabled because cgo
// is unavailable in this environment.
func testCommandArgs(args map[string]any, tags []string, maxTimeoutSeconds int) (cmdArgs []string, timeout time.Duration, note string, err error) {
	packages, err := commandPackages(args)
	if err != nil {
		return nil, 0, "", err
	}
	race, racePresent, err := strictBoolArg(args, "race")
	if err != nil {
		return nil, 0, "", err
	}
	if !racePresent {
		race = true
	}
	short, _, err := strictBoolArg(args, "short")
	if err != nil {
		return nil, 0, "", err
	}
	verbose, _, err := strictBoolArg(args, "verbose")
	if err != nil {
		return nil, 0, "", err
	}
	jsonOut, _, err := strictBoolArg(args, "json")
	if err != nil {
		return nil, 0, "", err
	}
	timeout, err = runTestsTimeoutArg(args, maxTimeoutSeconds)
	if err != nil {
		return nil, 0, "", err
	}
	coverprofile, err := coverprofileArg(args)
	if err != nil {
		return nil, 0, "", err
	}

	cmdArgs = []string{"test"}
	if race {
		if cgoEnabledFunc() {
			cmdArgs = append(cmdArgs, "-race")
		} else {
			note = "race detector disabled: cgo is unavailable in this environment (CGO_ENABLED=0)"
		}
	}
	cmdArgs = append(cmdArgs, "-count=1")
	if run := strArg(args, "run", ""); run != "" {
		cmdArgs = append(cmdArgs, "-run", run)
	}
	if short {
		cmdArgs = append(cmdArgs, "-short")
	}
	if verbose {
		cmdArgs = append(cmdArgs, "-v")
	}
	if jsonOut {
		cmdArgs = append(cmdArgs, "-json")
	}
	if coverprofile != "" {
		cmdArgs = append(cmdArgs, "-coverprofile="+coverprofile)
	}
	if len(tags) > 0 {
		cmdArgs = append(cmdArgs, "-tags="+strings.Join(tags, ","))
	}
	return append(cmdArgs, packages...), timeout, note, nil
}

// strictBoolArg reads an optional boolean argument, rejecting non-boolean
// values instead of silently falling back to a default.
func strictBoolArg(args map[string]any, key string) (value bool, present bool, err error) {
	raw, ok := args[key]
	if !ok || raw == nil {
		return false, false, nil
	}
	value, ok = raw.(bool)
	if !ok {
		return false, true, fmt.Errorf("%s must be a boolean", key)
	}
	return value, true, nil
}

// runTestsTimeoutArg validates timeout_seconds against the server bound.
func runTestsTimeoutArg(args map[string]any, maxTimeoutSeconds int) (time.Duration, error) {
	raw, ok := args["timeout_seconds"]
	if !ok || raw == nil {
		return defaultRunTestsTimeoutSeconds * time.Second, nil
	}
	value, ok := raw.(float64)
	if !ok || value != float64(int64(value)) {
		return 0, errors.New("timeout_seconds must be an integer number of seconds")
	}
	seconds := int64(value)
	if seconds < 1 || seconds > int64(maxTimeoutSeconds) {
		return 0, fmt.Errorf("timeout_seconds must be between 1 and %d", maxTimeoutSeconds)
	}
	return time.Duration(seconds) * time.Second, nil
}

func coverprofileArg(args map[string]any) (string, error) {
	raw, ok := args["coverprofile"]
	if !ok || raw == nil {
		return "", nil
	}
	path, ok := raw.(string)
	if !ok {
		return "", errors.New("coverprofile must be a string path")
	}
	path = strings.TrimSpace(path)
	if strings.HasPrefix(path, "-") {
		return "", fmt.Errorf("invalid coverprofile %q: path must not start with '-'", path)
	}
	return path, nil
}

// commandPackages accepts either an array of package patterns or a
// whitespace-separated string. Every token is validated before it reaches the
// go tool: a value such as "-exec=evil" would otherwise be parsed as a flag.
func commandPackages(args map[string]any) ([]string, error) {
	var tokens []string
	switch value := args["packages"].(type) {
	case nil:
	case string:
		tokens = strings.Fields(value)
	case []string:
		for _, item := range value {
			tokens = append(tokens, strings.Fields(item)...)
		}
	case []any:
		for i, item := range value {
			text, ok := item.(string)
			if !ok || strings.TrimSpace(text) == "" {
				return nil, fmt.Errorf("packages[%d] must be a non-empty string", i)
			}
			tokens = append(tokens, strings.Fields(text)...)
		}
	default:
		return nil, errors.New("packages must be a string or an array of strings")
	}
	if len(tokens) == 0 {
		tokens = []string{"./..."}
	}
	for _, token := range tokens {
		if strings.HasPrefix(token, "-") {
			return nil, fmt.Errorf("invalid package %q: package patterns must not start with '-'", token)
		}
	}
	return tokens, nil
}

func (t *toolset) reindex() mcp.Tool {
	return mcp.Tool{
		Name:        "reindex",
		Annotations: mutatingAnnotations(),
		Description: "Rebuild the go/packages + go/types semantic index from disk.",
		Exclusive:   true,
		InputSchema: object(nil),
		Run: func(ctx context.Context, _ map[string]any) (string, bool) {
			t := t.forCall(ctx)
			if err := t.src.RebuildContext(ctx); err != nil {
				return "reindex failed: " + err.Error(), true
			}
			status := t.src.Status()
			return render.JSON(map[string]any{
				"status":      "ok",
				"index_state": status.IndexState,
				"packages":    status.Packages,
				"symbols":     status.Symbols,
				"build_ms":    status.BuildMS,
			}), false
		},
	}
}

func runCommand(ctx context.Context, dir, bin string, args ...string) (string, bool) {
	return runCommandWithTimeout(ctx, dir, bin, commandTimeout, args...)
}

func runCommandWithTimeout(ctx context.Context, dir, bin string, timeout time.Duration, args ...string) (string, bool) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	//nolint:gosec // exec.CommandContext does not invoke a shell; arguments are passed directly.
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = dir
	// Kill descendants that keep stdout open after the parent is canceled.
	cmd.WaitDelay = 5 * time.Second
	// Cap retained output while the process runs. CombinedOutput would buffer
	// arbitrarily large stdout/stderr before truncation, which can exhaust
	// memory for a runaway test or linter.
	output := &boundedOutput{limit: maxCommandOutput}
	cmd.Stdout = output
	cmd.Stderr = output
	err := cmd.Run()
	out := output.Bytes()
	if err != nil {
		switch {
		case errors.Is(ctx.Err(), context.DeadlineExceeded):
			return fmt.Sprintf("FAILED (timeout after %s):\n%s", timeout, out), true
		case errors.Is(ctx.Err(), context.Canceled):
			return fmt.Sprintf("FAILED (context canceled):\n%s", out), true
		default:
			return fmt.Sprintf("FAILED (%v):\n%s", err, out), true
		}
	}
	return "OK:\n" + string(out), false
}

// boundedOutput retains at most limit bytes plus the few bytes needed to avoid
// splitting a UTF-8 rune. Further writes are counted but discarded so a
// subprocess cannot grow the buffer without bound.
type boundedOutput struct {
	mu        sync.Mutex
	limit     int
	buf       []byte
	truncated bool
}

func (b *boundedOutput) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()

	capacity := b.limit + utf8.UTFMax - 1
	if len(b.buf) < capacity {
		remaining := capacity - len(b.buf)
		if len(p) <= remaining {
			b.buf = append(b.buf, p...)
		} else {
			b.buf = append(b.buf, p[:remaining]...)
			b.truncated = true
		}
	} else if len(p) > 0 {
		b.truncated = true
	}
	if len(b.buf) > b.limit {
		b.truncated = true
	}
	return len(p), nil
}

func (b *boundedOutput) Bytes() []byte {
	b.mu.Lock()
	defer b.mu.Unlock()
	if !b.truncated {
		return append([]byte(nil), b.buf...)
	}
	return truncateCommandOutput(b.buf, b.limit)
}

// truncateCommandOutput keeps the longest prefix within limit that ends on a
// UTF-8 rune boundary and appends a marker.
func truncateCommandOutput(out []byte, limit int) []byte {
	if len(out) <= limit {
		return out
	}
	cut := limit
	for cut > 0 && !utf8.RuneStart(out[cut]) {
		cut--
	}
	truncated := append([]byte(nil), out[:cut]...)
	return append(truncated, []byte("\n... [output truncated at 64 KiB]")...)
}
