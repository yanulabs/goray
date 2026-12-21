package main

import (
	"bytes"
	"strings"
	"testing"
)

func TestCompletionScripts(t *testing.T) {
	for _, cmd := range completionCommands {
		_ = cmd
	}
	scripts := map[string]string{
		"bash": bashCompletionScript(),
		"zsh":  zshCompletionScript(),
		"fish": fishCompletionScript(),
	}
	for _, name := range []string{"serve", "export", "db", "index", "diff", "rules", "impact", "install", "uninstall", "version", "completion", "help"} {
		for shell, script := range scripts {
			if !strings.Contains(script, name) {
				t.Fatalf("%s completion missing command %q", shell, name)
			}
		}
	}
	for shell, script := range scripts {
		for _, flag := range []string{"goos", "goarch", "run-tests-max-timeout", "module", "package", "client", "scope", "dry-run", "target", "mode"} {
			token := "--" + flag
			if shell == "fish" {
				token = "-l " + flag
			}
			if !strings.Contains(script, token) {
				t.Fatalf("%s completion missing flag %s (%s)", shell, flag, token)
			}
		}
	}
	if !strings.Contains(scripts["bash"], "complete -F _goray goray") {
		t.Fatalf("bash script missing complete registration:\n%s", scripts["bash"])
	}
	if !strings.HasPrefix(scripts["zsh"], "#compdef goray") {
		t.Fatalf("zsh script missing #compdef header:\n%.100s", scripts["zsh"])
	}
	if !strings.Contains(scripts["fish"], "complete -c goray") {
		t.Fatalf("fish script missing complete -c goray:\n%s", scripts["fish"])
	}
	if !strings.Contains(scripts["bash"], "bash zsh fish") {
		t.Fatal("bash completion missing shell-name completion for the completion command")
	}
}

func TestRunCompletionValidation(t *testing.T) {
	var out bytes.Buffer
	if err := runCompletion([]string{"bash"}, &out); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "_goray") {
		t.Fatalf("bash output = %q", out.String())
	}
	for _, args := range [][]string{{}, {"powershell"}, {"bash", "extra"}} {
		out.Reset()
		if err := runCompletion(args, &out); err == nil {
			t.Fatalf("runCompletion(%v) succeeded, want usage error", args)
		}
	}
}
