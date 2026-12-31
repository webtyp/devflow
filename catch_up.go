package devflow

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"

	"webtyp.com/command"
	gitmod "webtyp.com/git"
)

const (
	catchUpCause       = "catch up with the ecosystem"
	reasonUncommitted  = "uncommitted work — not touched"
	errCatchUpLeftOut  = "modules left behind"
	catchUpNothingToDo = "✅ Every clean module already requires the latest versions"
)

var releaseTag = regexp.MustCompile(`^v\d+\.\d+\.\d+$`)

// CatchUp moves every module of the workspace to the latest tag of every module it requires, not only of what was
// just published: each one is visited once, after the modules it depends on, and receives all its new versions
// together. A module with uncommitted work is not touched, and a local replace is never dropped. The error names
// how many stayed behind.
// Example: err := goHandler.CatchUp("")
func (g *Go) CatchUp(searchPath string) error {
	dirs, err := g.findAllModulesExcluding(g.dependentsSearchPath(searchPath), nil)
	if err != nil {
		return err
	}
	moduleToDir := make(map[string]string, len(dirs))
	for dir, mod := range dirs {
		moduleToDir[mod] = dir
	}
	mods := make([]string, 0, len(moduleToDir))
	for mod := range moduleToDir {
		mods = append(mods, mod)
	}
	sort.Strings(mods)
	mods = foldChildSubmodules(mods, moduleToDir)

	latest := make(map[string]string, len(moduleToDir))
	for mod, dir := range moduleToDir {
		if tag := latestReleaseTag(dir); tag != "" {
			latest[mod] = tag
		}
	}

	nodes := make([]CascadeNode, 0, len(mods))
	for _, mod := range mods {
		deps, err := g.getModuleDependencies(moduleToDir[mod])
		if err != nil {
			return fmt.Errorf("%s: %w", mod, err)
		}
		node := CascadeNode{Dir: moduleToDir[mod], ModulePath: mod}
		for _, d := range deps {
			if _, ok := moduleToDir[d]; ok && d != mod {
				node.DependsOn = append(node.DependsOn, d)
			}
		}
		nodes = append(nodes, node)
	}
	nodes, err = topologicalSort(nodes)
	if err != nil {
		return err
	}

	report := g.walkDependencyOrder("Catch-up", nodes, latest, catchUpCause, staleBumps, g.updateCleanModule)

	var changed CascadeReport
	behind := 0
	for _, e := range report.Entries {
		if e.Detail == detailNoBumps {
			continue
		}
		changed.Entries = append(changed.Entries, e)
		if e.Status == CascadeStatusFailed || e.Detail == reasonUncommitted {
			behind++
		}
	}
	if len(changed.Entries) == 0 {
		g.consoleOutput(catchUpNothingToDo)
		return nil
	}
	g.printCascadeReport(changed)
	if behind > 0 {
		return fmt.Errorf("%s: %d (see the report)", errCatchUpLeftOut, behind)
	}
	return nil
}

// staleBumps is every requirement of the node older than the latest version known, except the ones go.mod replaces
// with a local folder: that is work in progress.
func staleBumps(node CascadeNode, latest map[string]string) ([]gitmod.DepBump, error) {
	required, err := requiredVersions(node.Dir)
	if err != nil {
		return nil, err
	}
	gomod := NewGoModHandler()
	gomod.SetRootDir(node.Dir)
	replaces, err := gomod.GetReplacePaths()
	if err != nil {
		return nil, err
	}
	var bumps []gitmod.DepBump
	for _, dep := range node.DependsOn {
		current, version := required[dep], latest[dep]
		if current == "" || version == "" || gitmod.CompareVersions(current, version) >= 0 {
			continue
		}
		replaced := false
		for _, r := range replaces {
			replaced = replaced || r.ModulePath == dep
		}
		if !replaced {
			bumps = append(bumps, gitmod.DepBump{ModulePath: dep, NewVersion: version})
		}
	}
	return bumps, nil
}

func requiredVersions(dir string) (map[string]string, error) {
	out, err := command.RunInDir(dir, "go", "mod", "edit", "-json")
	if err != nil {
		return nil, fmt.Errorf("go.mod of %s could not be read: %w", dir, err)
	}
	var file struct {
		Require []struct{ Path, Version string }
	}
	if err := json.Unmarshal([]byte(out), &file); err != nil {
		return nil, fmt.Errorf("go.mod of %s could not be read: %w", dir, err)
	}
	versions := make(map[string]string, len(file.Require))
	for _, r := range file.Require {
		versions[r.Path] = r.Version
	}
	return versions, nil
}

// latestReleaseTag is the highest vX.Y.Z tag of the module in dir ("folder/vX.Y.Z" for a module inside a
// repository), or "" when it was never released.
func latestReleaseTag(dir string) string {
	prefix, err := command.RunInDir(dir, "git", "rev-parse", "--show-prefix")
	if err != nil {
		return ""
	}
	prefix = strings.TrimSpace(prefix)
	out, err := command.RunInDir(dir, "git", "tag", "-l", "--sort=-version:refname", prefix+"v*")
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(out, "\n") {
		if tag := strings.TrimPrefix(strings.TrimSpace(line), prefix); releaseTag.MatchString(tag) {
			return tag
		}
	}
	return ""
}

// updateCleanModule is the catch-up turn of one module: a dirty tree belongs to whoever is working on it.
func (g *Go) updateCleanModule(node CascadeNode, bumps []gitmod.DepBump, rootCause string) (CascadeOutcome, error) {
	status, err := command.RunInDir(node.Dir, "git", "status", "--porcelain", "--", ".")
	if err != nil {
		return CascadeOutcome{}, fmt.Errorf("git status failed: %w", err)
	}
	if strings.TrimSpace(status) != "" {
		g.consoleOutput(fmt.Sprintf("📦 %s → skip (%s) ⏭", dependentDisplayName(node.Dir), reasonUncommitted))
		return CascadeOutcome{Status: CascadeStatusSkipped, Reason: reasonUncommitted}, nil
	}
	return g.defaultCascadeProcessor(node, bumps, rootCause)
}
