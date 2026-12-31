package install

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/yanulabs/goray/internal/skill"
)

// SkillOptions configures a skill install or uninstall.
type SkillOptions struct {
	BaseDir   string
	Name      string
	Mode      string
	SourceDir string
	DryRun    bool
}

// SkillResult describes a skill operation, including the embedded content and
// any managed link source written for dry-run reporting.
type SkillResult struct {
	Path          string
	Mode          string
	Source        string
	Content       string
	Existed       bool
	Changed       bool
	DestChanged   bool
	Skipped       bool
	Symlink       bool
	ManagedSource *FileResult
}

func skillSourceContent(sourceDir string, env Env) (string, error) {
	if sourceDir == "" {
		return string(skill.Content()), nil
	}
	sourceFile := joinPath(env.GOOS, sourceDir, "SKILL.md")
	data, err := os.ReadFile(sourceFile)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return "", fmt.Errorf("skill not found at %s", sourceFile)
		}
		return "", fmt.Errorf("%s: %w", sourceFile, err)
	}
	return string(data), nil
}

func ensureManagedSource(env Env, name, content string, dryRun bool) (*FileResult, error) {
	configHome, err := ConfigHome(env)
	if err != nil {
		return nil, err
	}
	managedDir := joinPath(env.GOOS, configHome, "goray", "skills", name)
	managedFile := joinPath(env.GOOS, managedDir, "SKILL.md")
	result := &FileResult{Path: managedFile, Content: content}
	data, readErr := os.ReadFile(managedFile)
	switch {
	case readErr == nil:
		result.Existed = true
		result.Changed = string(data) != content
	case !errors.Is(readErr, os.ErrNotExist):
		return nil, fmt.Errorf("%s: %w", managedFile, readErr)
	default:
		result.Changed = true
	}
	if !dryRun && result.Changed {
		if err := writeFileAtomic(managedFile, content, 0o644, result.Existed); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func skillCopyMatches(dest, content string) bool {
	info, err := os.Lstat(dest)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return false
	}
	entries, err := os.ReadDir(dest)
	if err != nil || len(entries) != 1 || entries[0].Name() != "SKILL.md" || entries[0].IsDir() {
		return false
	}
	data, err := os.ReadFile(filepath.Join(dest, "SKILL.md"))
	if err != nil {
		return false
	}
	return string(data) == content
}

func samePath(goos, first, second string) bool {
	first = cleanPath(goos, first)
	second = cleanPath(goos, second)
	if goos == "windows" {
		return strings.EqualFold(first, second)
	}
	return first == second
}

func sameLinkTarget(dest, current, target string) bool {
	if current == target {
		return true
	}
	if !filepath.IsAbs(current) {
		abs := filepath.Join(filepath.Dir(dest), current)
		if filepath.Clean(abs) == filepath.Clean(target) {
			return true
		}
	}
	return filepath.Clean(current) == filepath.Clean(target)
}

// InstallSkill installs the embedded skill (or a repository source directory)
// into the target base directory using copy or link mode.
func InstallSkill(opts SkillOptions, env Env) (SkillResult, error) {
	if !ValidName(opts.Name) {
		return SkillResult{}, fmt.Errorf("invalid skill name %q (use letters, digits, _ or -)", opts.Name)
	}
	if opts.BaseDir == "" {
		return SkillResult{}, errors.New("invalid skill destination")
	}
	if opts.Mode != "copy" && opts.Mode != "link" {
		return SkillResult{}, fmt.Errorf("invalid skill mode %q (use copy or link)", opts.Mode)
	}
	baseDir, err := ExpandPath(env, opts.BaseDir)
	if err != nil {
		return SkillResult{}, err
	}
	sourceDir := ""
	if opts.SourceDir != "" {
		sourceDir, err = ExpandPath(env, opts.SourceDir)
		if err != nil {
			return SkillResult{}, err
		}
	}
	content, err := skillSourceContent(sourceDir, env)
	if err != nil {
		return SkillResult{}, err
	}
	dest := joinPath(env.GOOS, baseDir, opts.Name)
	if sourceDir != "" && samePath(env.GOOS, dest, sourceDir) {
		return SkillResult{Path: dest, Mode: opts.Mode, Source: sourceDir, Content: content, Skipped: true}, nil
	}
	if opts.Mode == "copy" {
		return installSkillCopy(opts, env, baseDir, dest, content)
	}
	return installSkillLink(opts, env, baseDir, dest, sourceDir, content)
}

func installSkillCopy(opts SkillOptions, env Env, baseDir, dest, content string) (SkillResult, error) {
	info, statErr := os.Lstat(dest)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return SkillResult{}, fmt.Errorf("%s: %w", dest, statErr)
	}
	existed := statErr == nil
	changed := !existed || !skillCopyMatches(dest, content)
	result := SkillResult{
		Path:        dest,
		Mode:        "copy",
		Content:     content,
		Existed:     existed,
		Changed:     changed,
		DestChanged: changed,
		Symlink:     existed && info.Mode()&os.ModeSymlink != 0,
	}
	if opts.DryRun || !changed {
		return result, nil
	}
	if err := os.MkdirAll(baseDir, 0o750); err != nil {
		return SkillResult{}, fmt.Errorf("%s: %w", baseDir, err)
	}
	if err := os.RemoveAll(dest); err != nil {
		return SkillResult{}, fmt.Errorf("%s: %w", dest, err)
	}
	if err := writeFileAtomic(joinPath(env.GOOS, dest, "SKILL.md"), content, 0o644, false); err != nil {
		return SkillResult{}, err
	}
	return result, nil
}

func installSkillLink(opts SkillOptions, env Env, baseDir, dest, sourceDir, content string) (SkillResult, error) {
	linkTarget := sourceDir
	var managed *FileResult
	var err error
	if linkTarget == "" {
		configHome, homeErr := ConfigHome(env)
		if homeErr != nil {
			return SkillResult{}, homeErr
		}
		linkTarget = joinPath(env.GOOS, configHome, "goray", "skills", opts.Name)
		if samePath(env.GOOS, dest, linkTarget) {
			return SkillResult{Path: dest, Mode: "link", Source: linkTarget, Content: content, Skipped: true}, nil
		}
		managed, err = ensureManagedSource(env, opts.Name, content, opts.DryRun)
		if err != nil {
			return SkillResult{}, err
		}
	}
	if samePath(env.GOOS, dest, linkTarget) {
		return SkillResult{Path: dest, Mode: "link", Source: linkTarget, Content: content, Skipped: true}, nil
	}
	info, statErr := os.Lstat(dest)
	if statErr != nil && !errors.Is(statErr, os.ErrNotExist) {
		return SkillResult{}, fmt.Errorf("%s: %w", dest, statErr)
	}
	existed := statErr == nil
	linkChanged := true
	symlink := false
	if existed {
		symlink = info.Mode()&os.ModeSymlink != 0
		if symlink {
			if current, readErr := os.Readlink(dest); readErr == nil && sameLinkTarget(dest, current, linkTarget) {
				linkChanged = false
			}
		}
	}
	result := SkillResult{
		Path:          dest,
		Mode:          "link",
		Source:        linkTarget,
		Content:       content,
		Existed:       existed,
		Changed:       linkChanged || (managed != nil && managed.Changed),
		DestChanged:   linkChanged,
		Symlink:       symlink,
		ManagedSource: managed,
	}
	if opts.DryRun || !linkChanged {
		return result, nil
	}
	if err := os.MkdirAll(baseDir, 0o750); err != nil {
		return SkillResult{}, fmt.Errorf("%s: %w", baseDir, err)
	}
	if existed {
		if err := os.RemoveAll(dest); err != nil {
			return SkillResult{}, fmt.Errorf("%s: %w", dest, err)
		}
	}
	if err := os.Symlink(linkTarget, dest); err != nil {
		return SkillResult{}, fmt.Errorf("create skill symlink %s -> %s: %w", dest, linkTarget, err)
	}
	return result, nil
}

// UninstallSkill removes the installed skill directory or symlink for a target.
func UninstallSkill(opts SkillOptions, env Env) (SkillResult, error) {
	if !ValidName(opts.Name) {
		return SkillResult{}, fmt.Errorf("invalid skill name %q (use letters, digits, _ or -)", opts.Name)
	}
	if opts.BaseDir == "" {
		return SkillResult{}, errors.New("invalid skill destination")
	}
	baseDir, err := ExpandPath(env, opts.BaseDir)
	if err != nil {
		return SkillResult{}, err
	}
	sourceDir := ""
	if opts.SourceDir != "" {
		expanded, expandErr := ExpandPath(env, opts.SourceDir)
		if expandErr == nil && pathExistsDir(expanded) {
			sourceDir = expanded
		}
	}
	dest := joinPath(env.GOOS, baseDir, opts.Name)
	if sourceDir != "" && samePath(env.GOOS, dest, sourceDir) {
		return SkillResult{Path: dest, Skipped: true}, nil
	}
	info, err := os.Lstat(dest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return SkillResult{Path: dest}, nil
		}
		return SkillResult{}, fmt.Errorf("%s: %w", dest, err)
	}
	symlink := info.Mode()&os.ModeSymlink != 0
	result := SkillResult{Path: dest, Existed: true, Changed: true, DestChanged: true, Symlink: symlink}
	if !opts.DryRun {
		if err := os.RemoveAll(dest); err != nil {
			return SkillResult{}, fmt.Errorf("%s: %w", dest, err)
		}
	}
	return result, nil
}
