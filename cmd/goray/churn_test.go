package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

func cliChurnGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func cliChurnCommit(t *testing.T, root, author, email, date, message string, files map[string]string) {
	t.Helper()
	paths := make([]string, 0, len(files))
	for rel, body := range files {
		path := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		paths = append(paths, rel)
	}
	env := []string{
		"GIT_AUTHOR_NAME=" + author,
		"GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + author,
		"GIT_COMMITTER_EMAIL=" + email,
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}
	cliChurnGit(t, root, env, append([]string{"add", "--"}, paths...)...)
	cliChurnGit(t, root, env, "commit", "-q", "-m", message)
}

func TestParseSinceFlags(t *testing.T) {
	exportOpts, err := parseExportArgs([]string{"html", "--since", "30d", "."})
	if err != nil || exportOpts.since != "30d" || exportOpts.churnWindow != 30*24*time.Hour {
		t.Fatalf("parseExportArgs --since = %+v, %v", exportOpts, err)
	}
	serveOpts, err := parseServeArgs([]string{"--since", "12w", "/repo"})
	if err != nil || serveOpts.since != "12w" || serveOpts.churnWindow != 12*7*24*time.Hour {
		t.Fatalf("parseServeArgs --since = %+v, %v", serveOpts, err)
	}
	for _, args := range [][]string{
		{"html", "--since", "bogus", "."},
	} {
		if _, err := parseExportArgs(args); err == nil {
			t.Fatalf("parseExportArgs(%v) succeeded, want error", args)
		}
	}
	if _, err := parseServeArgs([]string{"--since", "0d", "/repo"}); err == nil {
		t.Fatal("parseServeArgs --since 0d succeeded, want error")
	}
}

func TestExportSinceFlowsToChurn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	cliChurnGit(t, root, nil, "init", "-q")
	cliChurnGit(t, root, nil, "config", "user.email", "test@example.com")
	cliChurnGit(t, root, nil, "config", "user.name", "Test")
	old := "package pkg\n\nfunc Old() int {\n\tif true { return 1 }\n\tif true { return 2 }\n\treturn 0\n}\n"
	hot := "package pkg\n\nfunc Hot() int {\n\tif true { return 1 }\n\tif true { return 2 }\n\tif true { return 3 }\n\treturn 0\n}\n"
	cliChurnCommit(t, root, "Dave", "dave@example.com", "2020-01-15T12:00:00Z", "old", map[string]string{
		"go.mod":     "module example.com/clichurn\n\ngo 1.23\n",
		"pkg/old.go": old,
	})
	cliChurnCommit(t, root, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "hot", map[string]string{
		"pkg/hot.go": hot,
	})
	cliChurnCommit(t, root, "Alice", "alice@example.com", "2020-06-01T12:00:00Z", "head", map[string]string{
		"README.md": "cli churn\n",
	})

	run := func(since string) map[string]any {
		t.Helper()
		var stdout, stderr bytes.Buffer
		opts := exportOptions{format: "json", path: root, since: since}
		if since == "150d" {
			opts.churnWindow = 150 * 24 * time.Hour
		}
		if err := export(context.Background(), opts, &stdout, &stderr, nil); err != nil {
			t.Fatalf("export json since=%q: %v\nstderr=%s", since, err, stderr.String())
		}
		var out map[string]any
		if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out
	}

	hotspot := func(out map[string]any, name string) map[string]any {
		t.Helper()
		raw, _ := out["top_hotspots"].([]any)
		for _, item := range raw {
			row, _ := item.(map[string]any)
			if row["name"] == name {
				return row
			}
		}
		t.Fatalf("hotspot %q missing: %v", name, raw)
		return nil
	}

	defaultOut := run("")
	if _, ok := hotspot(defaultOut, "Old")["churn"]; ok {
		t.Fatalf("old hotspot should not have churn in default 90d window: %v", hotspot(defaultOut, "Old"))
	}
	longOut := run("150d")
	if hotspot(longOut, "Old")["churn"] != float64(2) || hotspot(longOut, "Old")["commits"] != float64(1) {
		t.Fatalf("old hotspot with --since 150d = %v", hotspot(longOut, "Old"))
	}
}
