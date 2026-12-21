package main

import (
	"bytes"
	"flag"
	"sort"
	"strings"
	"testing"
)

func TestCompletionScripts(t *testing.T) {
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
		for _, flag := range []string{"goos", "goarch", "run-tests-max-timeout", "module", "package", "partial", "client", "scope", "dry-run", "target", "mode"} {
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

func TestCompletionCommandsDerivedFromFlagSets(t *testing.T) {
	byName := map[string]completionCommand{}
	for _, cmd := range completionCommands {
		byName[cmd.name] = cmd
	}
	flagNames := func(fs *flag.FlagSet) []string {
		var names []string
		fs.VisitAll(func(f *flag.Flag) {
			names = append(names, f.Name)
		})
		sort.Strings(names)
		return names
	}
	checkFlags := func(t *testing.T, name string, want []string) {
		t.Helper()
		cmd, ok := byName[name]
		if !ok {
			t.Fatalf("completion command %q missing", name)
		}
		want = append(want, "help")
		sort.Strings(want)
		got := append([]string(nil), cmd.flags...)
		sort.Strings(got)
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Fatalf("%s completion flags = %v, want %v", name, got, want)
		}
	}

	var serveOpts serveOptions
	checkFlags(t, "serve", flagNames(newServeFlagSet(&serveOpts)))
	var exportOpts exportOptions
	checkFlags(t, "export", flagNames(newExportFlagSet("html", &exportOpts)))
	var indexOpts indexOptions
	checkFlags(t, "index", flagNames(newIndexFlagSet(&indexOpts)))
	var diffOpts diffOptions
	checkFlags(t, "diff", flagNames(newDiffFlagSet(&diffOpts)))
	var rulesOpts rulesOptions
	checkFlags(t, "rules", flagNames(newRulesFlagSet(&rulesOpts)))
	var impactOpts impactOptions
	checkFlags(t, "impact", flagNames(newImpactFlagSet(&impactOpts)))
	var versionOpts versionOptions
	checkFlags(t, "version", flagNames(newVersionFlagSet(&versionOpts)))

	wantDB := map[string]bool{"help": true}
	for _, subcommand := range dbSubcommands {
		var opts dbOptions
		var tags string
		fs := newDBFlagSet(subcommand, &opts, &tags)
		fs.VisitAll(func(f *flag.Flag) {
			wantDB[f.Name] = true
		})
	}
	gotDB := map[string]bool{}
	for _, name := range byName["db"].flags {
		gotDB[name] = true
	}
	if len(gotDB) != len(wantDB) {
		t.Fatalf("db completion flags = %v, want %v", gotDB, wantDB)
	}
	for name := range wantDB {
		if !gotDB[name] {
			t.Fatalf("db completion missing flag %q", name)
		}
	}

	for _, want := range []string{"goos", "goarch", "timeout", "o", "out", "partial"} {
		if !containsString(byName["impact"].flags, want) {
			t.Fatalf("impact completion missing flag %q: %v", want, byName["impact"].flags)
		}
	}
	if !containsString(byName["rules"].flags, "partial") {
		t.Fatalf("rules completion missing --partial: %v", byName["rules"].flags)
	}
}

func TestCompletionScriptsUseShortFlagSyntax(t *testing.T) {
	bash := bashCompletionScript()
	zsh := zshCompletionScript()
	fish := fishCompletionScript()

	for _, tc := range []struct {
		shell  string
		cmd    string
		script string
	}{
		{"bash", "export", bash},
		{"zsh", "export", zsh},
	} {
		line := ""
		for _, candidate := range strings.Split(tc.script, "\n") {
			if strings.Contains(candidate, tc.cmd+")") {
				line = candidate
				break
			}
		}
		if line == "" {
			t.Fatalf("%s completion missing %s case", tc.shell, tc.cmd)
		}
		fields := strings.Fields(line)
		if !containsString(fields, "-o") || !containsString(fields, "--out") {
			t.Fatalf("%s %s completion line = %q, want -o and --out", tc.shell, tc.cmd, line)
		}
		if containsString(fields, "--o") {
			t.Fatalf("%s %s completion emitted --o: %q", tc.shell, tc.cmd, line)
		}
	}

	var fishExportLines []string
	for _, line := range strings.Split(fish, "\n") {
		if strings.Contains(line, "__fish_seen_subcommand_from export") {
			fishExportLines = append(fishExportLines, line)
		}
	}
	joined := strings.Join(fishExportLines, "\n")
	hasShortO := false
	hasLongOut := false
	for _, line := range fishExportLines {
		if strings.HasSuffix(line, " -s o") {
			hasShortO = true
		}
		if strings.HasSuffix(line, " -l o") {
			t.Fatalf("fish export completion emitted -l o:\n%s", joined)
		}
		if strings.HasSuffix(line, " -l out") {
			hasLongOut = true
		}
	}
	if !hasShortO {
		t.Fatalf("fish export completion missing -s o:\n%s", joined)
	}
	if !hasLongOut {
		t.Fatalf("fish export completion missing -l out:\n%s", joined)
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
