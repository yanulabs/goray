package index

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"
)

const (
	churnHotBody = `package pkg

func Hot() int {
	if true {
		return 1
	}
	if true {
		return 2
	}
	if true {
		return 3
	}
	return 0
}
`
	churnStableBody = `package pkg

func Stable() int {
	if true {
		return 1
	}
	if true {
		return 2
	}
	if true {
		return 3
	}
	if true {
		return 4
	}
	if true {
		return 5
	}
	return 0
}
`
	churnOldBody = `package pkg

func Old() int {
	if true {
		return 1
	}
	if true {
		return 2
	}
	return 0
}
`
)

func requireGit(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
}

func churnGit(t *testing.T, dir string, env []string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	cmd.Env = append(os.Environ(), env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func writeChurnFile(t *testing.T, root, rel, body string) {
	t.Helper()
	path := filepath.Join(root, filepath.FromSlash(rel))
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func initChurnRepo(t *testing.T, dir string) {
	t.Helper()
	churnGit(t, dir, nil, "init", "-q")
	churnGit(t, dir, nil, "config", "user.email", "test@example.com")
	churnGit(t, dir, nil, "config", "user.name", "Test")
}

func commitChurnFiles(t *testing.T, root, author, email, date, message string, files map[string]string) {
	t.Helper()
	paths := make([]string, 0, len(files))
	for rel, body := range files {
		writeChurnFile(t, root, rel, body)
		paths = append(paths, rel)
	}
	sort.Strings(paths)
	env := []string{
		"GIT_AUTHOR_NAME=" + author,
		"GIT_AUTHOR_EMAIL=" + email,
		"GIT_COMMITTER_NAME=" + author,
		"GIT_COMMITTER_EMAIL=" + email,
		"GIT_AUTHOR_DATE=" + date,
		"GIT_COMMITTER_DATE=" + date,
	}
	addArgs := append([]string{"add", "--"}, paths...)
	churnGit(t, root, env, addArgs...)
	churnGit(t, root, env, "commit", "-q", "-m", message)
}

// churnGitFixture creates a git repository whose HEAD commit is dated
// 2020-06-01. Using dates far in the past ensures the churn window is derived
// from the HEAD commit timestamp rather than the wall clock.
func churnGitFixture(t *testing.T) string {
	t.Helper()
	requireGit(t)
	root := t.TempDir()
	initChurnRepo(t, root)
	commitChurnFiles(t, root, "Dave", "dave@example.com", "2020-01-15T12:00:00Z", "old", map[string]string{
		"go.mod":     "module example.com/churn\n\ngo 1.23\n",
		"pkg/old.go": churnOldBody,
	})
	commitChurnFiles(t, root, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "add hot", map[string]string{
		"pkg/hot.go": churnHotBody,
	})
	commitChurnFiles(t, root, "Carol", "carol@example.com", "2020-05-22T12:00:00Z", "add stable", map[string]string{
		"pkg/stable.go": churnStableBody,
	})
	commitChurnFiles(t, root, "Bob", "bob@example.com", "2020-05-25T12:00:00Z", "hot 2", map[string]string{
		"pkg/hot.go": churnHotBody + "\n// commit 2\n",
	})
	commitChurnFiles(t, root, "Alice", "alice@example.com", "2020-05-30T12:00:00Z", "hot 3", map[string]string{
		"pkg/hot.go": churnHotBody + "\n// commit 2\n// commit 3\n",
	})
	commitChurnFiles(t, root, "Alice", "alice@example.com", "2020-06-01T12:00:00Z", "head", map[string]string{
		"README.md": "churn fixture\n",
	})
	return root
}

func buildChurnIndex(t *testing.T, root string, opts BuildOptions) *Index {
	t.Helper()
	idx, err := BuildWithOptionsContext(context.Background(), root, opts)
	if err != nil {
		t.Fatal(err)
	}
	return idx
}

func findHotspot(t *testing.T, items []Hotspot, name string) Hotspot {
	t.Helper()
	for _, item := range items {
		if item.Name == name {
			return item
		}
	}
	t.Fatalf("hotspot %q not found in %+v", name, items)
	return Hotspot{}
}

func TestParseChurnWindow(t *testing.T) {
	cases := []struct {
		input string
		want  time.Duration
		ok    bool
	}{
		{input: "", want: DefaultChurnWindow, ok: true},
		{input: "30", want: 30 * 24 * time.Hour, ok: true},
		{input: "90d", want: 90 * 24 * time.Hour, ok: true},
		{input: "12w", want: 12 * 7 * 24 * time.Hour, ok: true},
		{input: "1mo", want: 30 * 24 * time.Hour, ok: true},
		{input: "1y", want: 365 * 24 * time.Hour, ok: true},
		{input: "720h", want: 720 * time.Hour, ok: true},
		{input: "0d", ok: false},
		{input: "-1d", ok: false},
		{input: "bogus", ok: false},
		{input: "1.5d", ok: false},
		{input: "300y", ok: false},
		{input: "600y", ok: false},
		{input: "110000d", ok: false},
		{input: "110000", ok: false},
		{input: "30000mo", ok: false},
		{input: "1000000w", ok: false},
		{input: "2562048h", ok: false},
	}
	for _, tc := range cases {
		got, err := ParseChurnWindow(tc.input)
		if tc.ok {
			if err != nil || got != tc.want {
				t.Fatalf("ParseChurnWindow(%q) = %v, %v; want %v", tc.input, got, err, tc.want)
			}
			continue
		}
		if err == nil {
			t.Fatalf("ParseChurnWindow(%q) succeeded, want error", tc.input)
		}
	}
}

func TestHotspotChurnFromGit(t *testing.T) {
	root := churnGitFixture(t)
	idx := buildChurnIndex(t, root, BuildOptions{})

	files, _ := idx.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	hot := findHotspot(t, files, "pkg/hot.go")
	if hot.Churn != 5 || hot.Commits != 3 || hot.Authors != 2 || hot.ChurnRisk != 20 {
		t.Fatalf("hot.go churn = %+v, want churn=5 commits=3 authors=2 churn_risk=20", hot)
	}
	stable := findHotspot(t, files, "pkg/stable.go")
	if stable.Churn != 2 || stable.Commits != 1 || stable.Authors != 1 || stable.ChurnRisk != 12 {
		t.Fatalf("stable.go churn = %+v, want churn=2 commits=1 authors=1 churn_risk=12", stable)
	}
	old := findHotspot(t, files, "pkg/old.go")
	if old.Churn != 0 || old.Commits != 0 || old.Authors != 0 || old.ChurnRisk != 0 {
		t.Fatalf("old.go should have no churn in default window: %+v", old)
	}
	raw, err := json.Marshal(old)
	if err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{`"churn"`, `"commits"`, `"authors"`, `"churn_risk"`} {
		if strings.Contains(string(raw), key) {
			t.Fatalf("old hotspot JSON should omit %s: %s", key, raw)
		}
	}

	funcs, _ := idx.Hotspots(HotspotOptions{Target: "func", Limit: 100})
	if funcs[0].Name != "Stable" {
		t.Fatalf("default risk order = %s, want Stable", funcs[0].Name)
	}
	hotFunc := findHotspot(t, funcs, "Hot")
	if hotFunc.Churn != 5 || hotFunc.Commits != 3 || hotFunc.Authors != 2 || hotFunc.ChurnRisk != 20 {
		t.Fatalf("Hot function churn = %+v, want file-level multiplier values", hotFunc)
	}
	stableFunc := findHotspot(t, funcs, "Stable")
	if stableFunc.Churn != 2 || stableFunc.Commits != 1 || stableFunc.Authors != 1 || stableFunc.ChurnRisk != 12 {
		t.Fatalf("Stable function churn = %+v", stableFunc)
	}

	churnSorted, _ := idx.Hotspots(HotspotOptions{Target: "func", SortBy: "churn_risk", Limit: 100})
	if churnSorted[0].Name != "Hot" || churnSorted[1].Name != "Stable" {
		t.Fatalf("churn_risk order = %+v, want Hot then Stable", churnSorted)
	}
	fileChurnSorted, _ := idx.Hotspots(HotspotOptions{Target: "file", SortBy: "churn_risk", Limit: 100})
	if fileChurnSorted[0].Name != "pkg/hot.go" || fileChurnSorted[1].Name != "pkg/stable.go" {
		t.Fatalf("file churn_risk order = %+v", fileChurnSorted)
	}

	items, _, warning := idx.HotspotsWithWarning(HotspotOptions{Target: "file", Limit: 100})
	if warning != "" || len(items) == 0 {
		t.Fatalf("git repo warning = %q, items = %d", warning, len(items))
	}
}

func TestHotspotChurnSinceWindow(t *testing.T) {
	root := churnGitFixture(t)
	idx := buildChurnIndex(t, root, BuildOptions{})

	longWindow, _ := idx.Hotspots(HotspotOptions{Target: "file", Since: 150 * 24 * time.Hour, Limit: 100})
	old := findHotspot(t, longWindow, "pkg/old.go")
	if old.Churn != 2 || old.Commits != 1 || old.Authors != 1 || old.ChurnRisk != 6 {
		t.Fatalf("old.go with 150d window = %+v, want churn=2 commits=1 authors=1 churn_risk=6", old)
	}

	shortWindow, _ := idx.Hotspots(HotspotOptions{Target: "file", Since: 5 * 24 * time.Hour, Limit: 100})
	hot := findHotspot(t, shortWindow, "pkg/hot.go")
	if hot.Churn != 2 || hot.Commits != 1 || hot.Authors != 1 || hot.ChurnRisk != 8 {
		t.Fatalf("hot.go with 5d window = %+v, want churn=2 commits=1 authors=1 churn_risk=8", hot)
	}
	if stable := findHotspot(t, shortWindow, "pkg/stable.go"); stable.Churn != 0 {
		t.Fatalf("stable.go should be outside 5d window: %+v", stable)
	}

	configured := buildChurnIndex(t, root, BuildOptions{ChurnWindow: 150 * 24 * time.Hour})
	items, _ := configured.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	if got := findHotspot(t, items, "pkg/old.go"); got.Churn != 2 {
		t.Fatalf("configured default window old.go = %+v, want churn=2", got)
	}
}

func TestHotspotChurnDeterministicAndCachedPerHead(t *testing.T) {
	root := churnGitFixture(t)
	idx := buildChurnIndex(t, root, BuildOptions{})

	first, _ := idx.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	second, _ := idx.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	hotFirst := findHotspot(t, first, "pkg/hot.go")
	hotSecond := findHotspot(t, second, "pkg/hot.go")
	if hotFirst.Churn != hotSecond.Churn || hotFirst.Commits != hotSecond.Commits ||
		hotFirst.Authors != hotSecond.Authors || hotFirst.ChurnRisk != hotSecond.ChurnRisk || hotFirst.Commits != 3 {
		t.Fatalf("repeat query changed: %+v vs %+v", hotFirst, hotSecond)
	}

	commitChurnFiles(t, root, "Alice", "alice@example.com", "2020-06-02T12:00:00Z", "hot 4", map[string]string{
		"pkg/hot.go": churnHotBody + "\n// commit 2\n// commit 3\n// commit 4\n",
	})
	after, _ := idx.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	hotAfter := findHotspot(t, after, "pkg/hot.go")
	if hotAfter.Commits != 4 || hotAfter.Authors != 2 || hotAfter.Churn != 6 || hotAfter.ChurnRisk != 24 {
		t.Fatalf("new HEAD churn = %+v, want commits=4 authors=2 churn=6 churn_risk=24", hotAfter)
	}
}

func TestHotspotChurnUnavailableOutsideGit(t *testing.T) {
	dir := writeGoModule(t, map[string]string{
		"go.mod":        "module example.com/nogit\n\ngo 1.23\n",
		"pkg/stable.go": churnStableBody,
		"pkg/hot.go":    churnHotBody,
	})
	idx := buildChurnIndex(t, dir, BuildOptions{})

	items, _, warning := idx.HotspotsWithWarning(HotspotOptions{Target: "func", Limit: 100})
	if warning != churnNotGitWarning {
		t.Fatalf("outside git warning = %q, want %q", warning, churnNotGitWarning)
	}
	if idx.ChurnWarning(0) != warning {
		t.Fatalf("ChurnWarning = %q, want %q", idx.ChurnWarning(0), warning)
	}
	if items[0].Name != "Stable" {
		t.Fatalf("default risk order outside git = %+v", items)
	}
	for _, item := range items {
		if item.Churn != 0 || item.Commits != 0 || item.Authors != 0 || item.ChurnRisk != 0 {
			t.Fatalf("outside git item has churn fields: %+v", item)
		}
		raw, err := json.Marshal(item)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(raw), "churn") || strings.Contains(string(raw), "commits") {
			t.Fatalf("outside git JSON changed: %s", raw)
		}
	}
	fallback, _ := idx.Hotspots(HotspotOptions{Target: "func", SortBy: "churn_risk", Limit: 100})
	if fallback[0].Name != "Stable" {
		t.Fatalf("churn_risk outside git should fall back to risk order: %+v", fallback)
	}
}

func TestHotspotChurnShallowClone(t *testing.T) {
	root := churnGitFixture(t)
	shallow := filepath.Join(t.TempDir(), "shallow")
	churnGit(t, t.TempDir(), nil, "clone", "-q", "--depth", "1", "file://"+filepath.ToSlash(root), shallow)
	if got := churnGit(t, shallow, nil, "rev-parse", "--is-shallow-repository"); got != "true" {
		t.Fatalf("clone is-shallow-repository = %q, want true", got)
	}
	idx := buildChurnIndex(t, shallow, BuildOptions{})
	if warning := idx.ChurnWarning(0); warning != churnShallowWarning {
		t.Fatalf("shallow warning = %q, want %q", warning, churnShallowWarning)
	}
	items, _, warning := idx.HotspotsWithWarning(HotspotOptions{Target: "file", Limit: 100})
	if warning != churnShallowWarning {
		t.Fatalf("shallow hotspot warning = %q", warning)
	}
	if items[0].Name != "pkg/stable.go" {
		t.Fatalf("shallow default order = %+v", items)
	}
	for _, item := range items {
		if item.Churn != 0 || item.Commits != 0 || item.ChurnRisk != 0 {
			t.Fatalf("shallow clone exposed churn: %+v", item)
		}
	}
	fallback, _ := idx.Hotspots(HotspotOptions{Target: "file", SortBy: "churn_risk", Limit: 100})
	if fallback[0].Name != "pkg/stable.go" {
		t.Fatalf("shallow churn_risk should fall back to risk order: %+v", fallback)
	}
}

func TestHotspotChurnNestedModuleRoot(t *testing.T) {
	requireGit(t)
	repo := t.TempDir()
	initChurnRepo(t, repo)
	commitChurnFiles(t, repo, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "nested", map[string]string{
		"sub/go.mod":       "module example.com/nested\n\ngo 1.23\n",
		"sub/pkg/hot.go":   churnHotBody,
		"other/ignored.go": "package other\n",
	})
	idx := buildChurnIndex(t, filepath.Join(repo, "sub"), BuildOptions{})
	items, _ := idx.Hotspots(HotspotOptions{Target: "file", Limit: 100})
	hot := findHotspot(t, items, "pkg/hot.go")
	if hot.Commits != 1 || hot.Authors != 1 || hot.Churn != 2 {
		t.Fatalf("nested module root churn = %+v", hot)
	}
}

func TestHotspotChurnNonASCIIAndShowSignature(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	initChurnRepo(t, root)
	churnGit(t, root, nil, "config", "log.showSignature", "true")
	commitChurnFiles(t, root, "Alice", "alice@example.com", "2020-05-20T12:00:00Z", "non-ascii", map[string]string{
		"go.mod":        "module example.com/nonascii\n\ngo 1.23\n",
		"pkg/café.go":   "package pkg\n\nfunc Cafe() int { return 1 }\n",
		"pkg/stable.go": churnStableBody,
	})
	idx := buildChurnIndex(t, root, BuildOptions{})
	items, _, warning := idx.HotspotsWithWarning(HotspotOptions{Target: "file", Limit: 100})
	if warning != "" {
		t.Fatalf("non-ASCII fixture warning = %q", warning)
	}
	cafe := findHotspot(t, items, "pkg/café.go")
	if cafe.Commits != 1 || cafe.Authors != 1 || cafe.Churn != 2 {
		t.Fatalf("non-ASCII file churn = %+v, want commits=1 authors=1 churn=2", cafe)
	}
}

func TestHotspotChurnUnbornHead(t *testing.T) {
	requireGit(t)
	root := t.TempDir()
	initChurnRepo(t, root)
	writeChurnFile(t, root, "go.mod", "module example.com/unborn\n\ngo 1.23\n")

	snapshot := loadChurnSnapshot(root, DefaultChurnWindow)
	if snapshot.available || snapshot.warning != churnNoHistoryWarning {
		t.Fatalf("unborn HEAD snapshot = available:%v warning:%q, want %q", snapshot.available, snapshot.warning, churnNoHistoryWarning)
	}
	idx := &Index{RootDir: root}
	if got := idx.ChurnWarning(0); got != churnNoHistoryWarning {
		t.Fatalf("unborn HEAD ChurnWarning = %q, want %q", got, churnNoHistoryWarning)
	}
}

func TestHotspotChurnMissingGit(t *testing.T) {
	root := churnGitFixture(t)
	t.Setenv("PATH", t.TempDir())
	snapshot := loadChurnSnapshot(root, DefaultChurnWindow)
	if snapshot.available || snapshot.warning != churnUnavailableWarning {
		t.Fatalf("missing git snapshot = available:%v warning:%q, want %q", snapshot.available, snapshot.warning, churnUnavailableWarning)
	}
}
