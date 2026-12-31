package devflow

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"webtyp.com/command"
)

type publishedSubmodule struct {
	rel        string // slash-separated relative path from repo root, e.g. "stories"
	modulePath string // full Go module path, e.g. "github.com/veltylabs/service_catalog/stories"
}

var privateSubmoduleDirs = map[string]bool{
	"tests":        true,
	"testdata":     true,
	"testproject":  true,
	"bench":        true,
	"compare":      true,
	"examples":     true,
	"vendor":       true,
	"node_modules": true,
}

func isPrivateSubmoduleDir(relSlash string) bool {
	for _, seg := range strings.Split(relSlash, "/") {
		if seg == "" || strings.HasPrefix(seg, ".") || strings.HasPrefix(seg, "_") || privateSubmoduleDirs[seg] {
			return true
		}
	}
	return false
}

// publishableSubmodules returns nested Go modules inside g.rootDir whose module path is
// parentModulePath + "/" + rel and that do not live under private/test directories.
func (g *Go) publishableSubmodules(parentModulePath string) []publishedSubmodule {
	if g.rootDir == "" || parentModulePath == "" {
		return nil
	}
	absRoot, err := filepath.Abs(g.rootDir)
	if err != nil {
		return nil
	}
	var subs []publishedSubmodule
	_ = filepath.Walk(absRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.IsDir() {
			name := info.Name()
			if path != absRoot && (strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") || privateSubmoduleDirs[name]) {
				return filepath.SkipDir
			}
			return nil
		}
		if info.Name() != "go.mod" {
			return nil
		}
		absDir, err := filepath.Abs(filepath.Dir(path))
		if err != nil || absDir == absRoot {
			return nil
		}
		rel, err := filepath.Rel(absRoot, absDir)
		if err != nil {
			return nil
		}
		relSlash := filepath.ToSlash(rel)
		if isPrivateSubmoduleDir(relSlash) {
			return nil
		}
		subMod, err := modulePathOf(absDir)
		if err != nil || subMod != parentModulePath+"/"+relSlash {
			return nil
		}
		subs = append(subs, publishedSubmodule{rel: relSlash, modulePath: subMod})
		return nil
	})
	return subs
}

func modulePathOf(dir string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return "", err
	}
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "module ") {
			return strings.TrimSpace(strings.TrimPrefix(line, "module ")), nil
		}
	}
	return "", fmt.Errorf("module directive not found in %s", dir)
}

func (g *Go) headTags() []string {
	if g.rootDir == "" {
		return nil
	}
	out, err := command.Exec("git", "-C", g.rootDir, "tag", "--points-at", "HEAD").Output()
	if err != nil {
		return nil
	}
	var tags []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if t := strings.TrimSpace(line); t != "" {
			tags = append(tags, t)
		}
	}
	return tags
}

func (g *Go) hasHeadTag(tag string) bool {
	for _, t := range g.headTags() {
		if t == tag {
			return true
		}
	}
	return false
}

func (g *Go) missingSubmoduleTags(parentModulePath, version string) []publishedSubmodule {
	if version == "" {
		return nil
	}
	var missing []publishedSubmodule
	for _, sub := range append(g.asNestedModule(parentModulePath), g.publishableSubmodules(parentModulePath)...) {
		if !g.hasHeadTag(sub.rel + "/" + version) {
			missing = append(missing, sub)
		}
	}
	return missing
}

// asNestedModule returns g.rootDir itself, with its path from the repository root, when it is a publishable module
// nested in a larger repository; nothing when it is the repository root. The cascade publishes such a module from its
// own folder, and Go only finds it under <rel>/<version>: with the plain tag alone, auth/stories v0.0.258 to v0.0.260
// did not exist for the modules that needed them (2026-12-31).
func (g *Go) asNestedModule(modulePath string) []publishedSubmodule {
	if g.rootDir == "" || modulePath == "" {
		return nil
	}
	out, err := command.Exec("git", "-C", g.rootDir, "rev-parse", "--show-prefix").Output()
	if err != nil {
		return nil
	}
	rel := strings.Trim(strings.TrimSpace(string(out)), "/")
	if rel == "" || isPrivateSubmoduleDir(rel) || !strings.HasSuffix(modulePath, "/"+rel) {
		return nil
	}
	return []publishedSubmodule{{rel: rel, modulePath: modulePath}}
}

// publishSubmoduleTags creates and pushes <rel>/<version> tags for every publishable submodule
// that does not already carry that tag on HEAD.
func (g *Go) publishSubmoduleTags(parentModulePath, version string) ([]string, error) {
	if g.git == nil || version == "" {
		return nil, nil
	}
	var created []string
	for _, sub := range g.missingSubmoduleTags(parentModulePath, version) {
		subTag := sub.rel + "/" + version
		if _, err := g.git.CreateTag(subTag); err != nil {
			return created, fmt.Errorf("create submodule tag %s: %w", subTag, err)
		}
		if _, err := g.git.PushWithTags(subTag); err != nil {
			return created, fmt.Errorf("push submodule tag %s: %w", subTag, err)
		}
		created = append(created, subTag)
	}
	return created, nil
}

// cascadeSubmodules updates dependents of every publishable submodule whose <rel>/<version>
// tag points at HEAD.
func (g *Go) cascadeSubmodules(parentModulePath, version, searchPath string) error {
	for _, sub := range g.publishableSubmodules(parentModulePath) {
		if !g.hasHeadTag(sub.rel + "/" + version) {
			continue
		}
		if err := g.cascade(sub.modulePath, version, searchPath); err != nil {
			return err
		}
	}
	return nil
}

// syncInternalSubmodules finds all submodules inside the current repo that depend
// on the parent module, and prepares them for the upcoming release:
// 1. Ensures they have a relative replace pointing to the parent.
// 2. Bumps their requirement of the parent module to the nextTag.
// 3. Runs 'go mod tidy'.
// These changes are made pre-commit so they are included in the release tag.
func (g *Go) syncInternalSubmodules(parentModulePath, nextTag string) error {
	absRoot, _ := filepath.Abs(g.rootDir)

	// 1. Find all go.mod files inside the repo (excluding root)
	var submods []string
	err := filepath.Walk(absRoot, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return nil
		}
		if info.Name() == "go.mod" {
			absDir, _ := filepath.Abs(filepath.Dir(path))
			if absDir != absRoot {
				submods = append(submods, absDir)
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	for _, subDir := range submods {
		if !g.HasDependency(filepath.Join(subDir, "go.mod"), parentModulePath) {
			continue
		}

		g.log(fmt.Sprintf("Syncing internal submodule: %s", filepath.Base(subDir)))

		// 1. Ensure relative replace
		rel, err := filepath.Rel(subDir, absRoot)
		if err != nil {
			continue
		}

		gomod := NewGoModHandler()
		gomod.SetRootDir(subDir)
		gomod.EnsureReplace(parentModulePath, rel)
		if err := gomod.Save(); err != nil {
			return fmt.Errorf("failed to save submodule go.mod: %w", err)
		}

		// 2. Bump requirement to nextTag
		// Note: We use go get parent@tag. Since we have a replace, this just updates go.mod
		// without needing the tag to be published yet.
		target := fmt.Sprintf("%s@%s", parentModulePath, nextTag)
		if _, err := command.RunInDir(subDir, "go", "get", target); err != nil {
			// If it fails (e.g. tag doesn't exist yet and proxy is used),
			// we might need to use a different approach or just ignore if it's not strictly needed
			// for the build (because of the replace).
			// But gopush's goal is to have the correct version in go.mod.
			// Try with GOPROXY=off or similar?
			// Actually, 'go get' should work if the replace is there and we are just updating the version string.
			g.log(fmt.Sprintf("Warning: go get %s failed in %s: %v", target, subDir, err))
		}

		// 3. Tidy
		if _, err := command.RunInDir(subDir, "go", "mod", "tidy"); err != nil {
			return fmt.Errorf("go mod tidy failed in %s: %w", subDir, err)
		}
	}

	return nil
}
