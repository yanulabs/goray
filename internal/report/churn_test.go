package report

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/yanulabs/goray/internal/index"
)

func reportChurnGit(t *testing.T, dir string, env []string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
}

func writeReportChurnFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitReportChurn(t *testing.T, root, author, email, date, message string, files map[string]string) {
	t.Helper()
	paths := make([]string, 0, len(files))
	for rel, body := range files {
		writeReportChurnFile(t, root, rel, body)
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
	reportChurnGit(t, root, env, append([]string{"add", "--"}, paths...)...)
	reportChurnGit(t, root, env, "commit", "-q", "-m", message)
}

func TestReportSymbolsExposeGitChurn(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	root := t.TempDir()
	reportChurnGit(t, root, nil, "init", "-q")
	reportChurnGit(t, root, nil, "config", "user.email", "test@example.com")
	reportChurnGit(t, root, nil, "config", "user.name", "Test")
	hot := `package pkg

func Hot() int {
	if true { return 1 }
	if true { return 2 }
	if true { return 3 }
	return 0
}
`
	commitReportChurn(t, root, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "add", map[string]string{
		"go.mod":     "module example.com/reportchurn\n\ngo 1.23\n",
		"pkg/hot.go": hot,
	})
	commitReportChurn(t, root, "Bob", "bob@example.com", "2020-05-25T12:00:00Z", "edit", map[string]string{
		"pkg/hot.go": hot + "\n// edit 1\n",
	})
	commitReportChurn(t, root, "Alice", "alice@example.com", "2020-05-30T12:00:00Z", "edit2", map[string]string{
		"pkg/hot.go": hot + "\n// edit 1\n// edit 2\n",
	})
	commitReportChurn(t, root, "Alice", "alice@example.com", "2020-06-01T12:00:00Z", "head", map[string]string{
		"README.md": "report churn\n",
	})
	idx, err := index.BuildWithOptionsContext(context.Background(), root, index.BuildOptions{})
	if err != nil {
		t.Fatal(err)
	}
	reportData, err := Build(context.Background(), idx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var hotRow *struct {
		churn, commits, authors, risk int
	}
	for i := range reportData.Symbols {
		row := reportData.Symbols[i]
		if row.Name == "Hot" {
			hotRow = &struct {
				churn, commits, authors, risk int
			}{row.Churn, row.Commits, row.Authors, row.ChurnRisk}
		}
	}
	if hotRow == nil {
		t.Fatalf("Hot symbol missing from report: %+v", reportData.Symbols)
	}
	if hotRow.churn != 5 || hotRow.commits != 3 || hotRow.authors != 2 || hotRow.risk != 20 {
		t.Fatalf("report churn = %+v, want churn=5 commits=3 authors=2 risk=20", hotRow)
	}
	var hotspot *struct {
		churn, commits, risk int
	}
	for i := range reportData.Hotspots {
		row := reportData.Hotspots[i]
		if row.Name == "Hot" {
			hotspot = &struct {
				churn, commits, risk int
			}{row.Churn, row.Commits, row.ChurnRisk}
		}
	}
	if hotspot == nil || hotspot.churn != 5 || hotspot.commits != 3 || hotspot.risk != 20 {
		t.Fatalf("report hotspot churn = %+v", hotspot)
	}
}
