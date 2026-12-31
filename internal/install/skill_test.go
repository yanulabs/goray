package install

import (
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/yanulabs/goray/internal/skill"
)

func testSkillEnv(t *testing.T) (Env, string, string) {
	t.Helper()
	home := t.TempDir()
	configHome := filepath.Join(home, ".config")
	env := mapEnv("linux", t.TempDir(), map[string]string{
		"HOME":            home,
		"XDG_CONFIG_HOME": configHome,
	})
	return env, home, configHome
}

func TestInstallSkillCopyAndUninstall(t *testing.T) {
	env, _, configHome := testSkillEnv(t)
	baseDir := filepath.Join(configHome, "opencode", "skills")
	opts := SkillOptions{BaseDir: baseDir, Name: "goray", Mode: "copy"}
	dry, err := InstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray", Mode: "copy", DryRun: true}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !dry.Changed || !dry.DestChanged || dry.Content != string(skill.Content()) {
		t.Fatalf("dry-run result = %+v", dry)
	}
	if _, err := os.Stat(filepath.Join(baseDir, "goray")); !os.IsNotExist(err) {
		t.Fatalf("dry-run created skill dir: %v", err)
	}
	result, err := InstallSkill(opts, env)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Changed || result.Mode != "copy" {
		t.Fatalf("install result = %+v", result)
	}
	dest := filepath.Join(baseDir, "goray")
	got, err := os.ReadFile(filepath.Join(dest, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != string(skill.Content()) {
		t.Fatalf("installed SKILL.md differs from embedded content")
	}
	second, err := InstallSkill(opts, env)
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Fatalf("repeated copy install changed skill: %+v", second)
	}
	uninstallDry, err := UninstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray", DryRun: true}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstallDry.Changed || uninstallDry.Symlink {
		t.Fatalf("unexpected symlink flag for copy uninstall dry-run: %+v", uninstallDry)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatalf("dry-run uninstall removed skill: %v", err)
	}
	uninstalled, err := UninstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed || uninstalled.Symlink {
		t.Fatalf("uninstall result = %+v", uninstalled)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("skill dir still exists after uninstall: %v", err)
	}
	again, err := UninstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed || again.Existed {
		t.Fatalf("second uninstall result = %+v", again)
	}
}

func TestInstallSkillLinkManagedSource(t *testing.T) {
	env, _, configHome := testSkillEnv(t)
	baseDir := filepath.Join(t.TempDir(), "skills")
	opts := SkillOptions{BaseDir: baseDir, Name: "goray", Mode: "link"}
	dry, err := InstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray", Mode: "link", DryRun: true}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !dry.Changed || dry.ManagedSource == nil || !dry.ManagedSource.Changed {
		t.Fatalf("dry-run link result = %+v", dry)
	}
	if _, err := os.Stat(dry.Path); !os.IsNotExist(err) {
		t.Fatalf("dry-run created symlink: %v", err)
	}
	result, err := InstallSkill(opts, env)
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if !result.Changed || result.Source == "" {
		t.Fatalf("link result = %+v", result)
	}
	info, err := os.Lstat(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("%s is not a symlink", result.Path)
	}
	target, err := os.Readlink(result.Path)
	if err != nil {
		t.Fatal(err)
	}
	if target != result.Source {
		t.Fatalf("symlink target = %q, want %q", target, result.Source)
	}
	managed := filepath.Join(configHome, "goray", "skills", "goray", "SKILL.md")
	data, err := os.ReadFile(managed)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(skill.Content()) {
		t.Fatal("managed skill source differs from embedded content")
	}
	second, err := InstallSkill(opts, env)
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Fatalf("repeated link install changed skill: %+v", second)
	}
	uninstallDry, err := UninstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray", DryRun: true}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstallDry.Changed || !uninstallDry.Symlink {
		t.Fatalf("uninstall dry-run result = %+v", uninstallDry)
	}
	if _, err := os.Lstat(result.Path); err != nil {
		t.Fatalf("dry-run uninstall removed symlink: %v", err)
	}
	uninstalled, err := UninstallSkill(SkillOptions{BaseDir: baseDir, Name: "goray"}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstalled.Changed || !uninstalled.Symlink {
		t.Fatalf("uninstall result = %+v", uninstalled)
	}
	if _, err := os.Lstat(result.Path); !os.IsNotExist(err) {
		t.Fatalf("symlink still exists after uninstall: %v", err)
	}
	if _, err := os.Stat(managed); err != nil {
		t.Fatalf("managed source removed with symlink: %v", err)
	}
}

func TestInstallSkillFromSourceAndSkipSourceDirectory(t *testing.T) {
	env, _, _ := testSkillEnv(t)
	sourceDir := filepath.Join(t.TempDir(), "skills", "goray")
	custom := "---\nname: goray\n---\n\ncustom source\n"
	writeTestFile(t, filepath.Join(sourceDir, "SKILL.md"), custom)
	baseDir := filepath.Join(t.TempDir(), "target-skills")
	result, err := InstallSkill(SkillOptions{
		BaseDir: baseDir, Name: "goray", Mode: "copy", SourceDir: sourceDir,
	}, env)
	if err != nil {
		t.Fatal(err)
	}
	if result.Content != custom {
		t.Fatalf("content = %q, want custom source", result.Content)
	}
	got, err := os.ReadFile(filepath.Join(result.Path, "SKILL.md"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != custom {
		t.Fatalf("installed content = %q", got)
	}
	linkResult, err := InstallSkill(SkillOptions{
		BaseDir: baseDir, Name: "goray", Mode: "link", SourceDir: sourceDir,
	}, env)
	if err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlinks unavailable: %v", err)
		}
		t.Fatal(err)
	}
	if linkResult.Source != sourceDir {
		t.Fatalf("link source = %q, want %q", linkResult.Source, sourceDir)
	}
	if _, err := os.Lstat(linkResult.Path); err != nil {
		t.Fatal(err)
	}
	// Installing into the parent of the source directory skips the source dir.
	skipBase := filepath.Dir(sourceDir)
	skipped, err := InstallSkill(SkillOptions{
		BaseDir: skipBase, Name: "goray", Mode: "copy", SourceDir: sourceDir,
	}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !skipped.Skipped {
		t.Fatalf("source directory install was not skipped: %+v", skipped)
	}
	uninstallSkip, err := UninstallSkill(SkillOptions{
		BaseDir: skipBase, Name: "goray", SourceDir: sourceDir,
	}, env)
	if err != nil {
		t.Fatal(err)
	}
	if !uninstallSkip.Skipped {
		t.Fatalf("source directory uninstall was not skipped: %+v", uninstallSkip)
	}
	if _, err := os.Stat(sourceDir); err != nil {
		t.Fatalf("source directory was removed: %v", err)
	}
}

func TestInstallSkillMissingSource(t *testing.T) {
	env, _, _ := testSkillEnv(t)
	missing := filepath.Join(t.TempDir(), "missing")
	if _, err := InstallSkill(SkillOptions{
		BaseDir: filepath.Join(t.TempDir(), "skills"), Name: "goray", Mode: "copy", SourceDir: missing,
	}, env); err == nil {
		t.Fatal("missing source directory did not fail")
	}
}

func TestInstallSkillRejectsInvalidOptions(t *testing.T) {
	env, _, _ := testSkillEnv(t)
	if _, err := InstallSkill(SkillOptions{BaseDir: t.TempDir(), Name: "bad/name", Mode: "copy"}, env); err == nil {
		t.Fatal("invalid name accepted")
	}
	if _, err := InstallSkill(SkillOptions{BaseDir: t.TempDir(), Name: "goray", Mode: "other"}, env); err == nil {
		t.Fatal("invalid mode accepted")
	}
	if _, err := InstallSkill(SkillOptions{Name: "goray", Mode: "copy"}, env); err == nil {
		t.Fatal("empty base dir accepted")
	}
}
