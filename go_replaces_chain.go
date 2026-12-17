package devflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	gitmod "webtyp.com/git"
)

const (
	errReplaceCyclePrefix   = "replace dependency cycle detected"
	errReplaceTargetMissing = "replaced module directory has no go.mod"
	errReplaceActiveSession = "replaced module has an active codejob session"
	errReplaceChainStopped  = "publish chain stopped"
)

type publishedModule struct {
	dir        string
	modulePath string
	tag        string
}

// directExternalReplaces returns deduplicated local replaces from repoDir and its
// submodules, excluding self-references within repoDir.
func directExternalReplaces(repoDir string) ([]ReplaceEntry, error) {
	seen := make(map[string]bool)
	var out []ReplaceEntry
	sep := string(filepath.Separator)

	for _, dir := range append([]string{repoDir}, findSubModuleDirs(repoDir)...) {
		gomod := &GoModHandler{}
		gomod.SetRootDir(dir)
		entries, err := gomod.GetReplacePaths()
		if err != nil {
			rel, _ := filepath.Rel(repoDir, filepath.Join(dir, "go.mod"))
			return nil, fmt.Errorf("%s replaces could not be read: %w", rel, err)
		}
		for _, e := range entries {
			if e.LocalPath == repoDir || strings.HasPrefix(e.LocalPath, repoDir+sep) {
				continue
			}
			if seen[e.ModulePath] {
				continue
			}
			seen[e.ModulePath] = true
			out = append(out, e)
		}
	}
	return out, nil
}

// buildUnpublishedReplaceGraph discovers all unpublished local replace dependencies
// transitively from rootDir, validates pre-flight invariants (cycles, existing go.mod,
// no active codejob session), and returns them in topological order (leaves first).
func buildUnpublishedReplaceGraph(rootDir string) ([]CascadeNode, error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, err
	}
	rootModPath, _ := modulePathOf(absRoot)

	visiting := make(map[string]bool)
	visited := make(map[string]bool)
	nodesByMod := make(map[string]CascadeNode)
	depsByMod := make(map[string]map[string]bool)

	var visit func(currDir, currMod string) error
	visit = func(currDir, currMod string) error {
		visiting[currDir] = true
		defer delete(visiting, currDir)

		entries, err := directExternalReplaces(currDir)
		if err != nil {
			return err
		}

		for _, e := range entries {
			if e.LocalPath == absRoot || visiting[e.LocalPath] {
				return fmt.Errorf("%s: %s -> %s", errReplaceCyclePrefix, currMod, e.ModulePath)
			}
			if _, err := os.Stat(filepath.Join(e.LocalPath, "go.mod")); err != nil {
				return fmt.Errorf("%s: %s => %s", errReplaceTargetMissing, e.ModulePath, e.LocalPath)
			}

			_, why := publishedTag(e.LocalPath)
			if why == "" {
				continue
			}

			if CodejobPhaseOf(e.LocalPath) == PhaseRunning {
				return fmt.Errorf("%s: %s (%s)", errReplaceActiveSession, e.ModulePath, ErrPushBlockedActiveCodejob)
			}

			if _, exists := nodesByMod[e.ModulePath]; !exists {
				nodesByMod[e.ModulePath] = CascadeNode{
					Dir:        e.LocalPath,
					ModulePath: e.ModulePath,
				}
			}
			if currDir != absRoot {
				if depsByMod[currMod] == nil {
					depsByMod[currMod] = make(map[string]bool)
				}
				depsByMod[currMod][e.ModulePath] = true
			}

			if !visited[e.LocalPath] {
				depMod, _ := modulePathOf(e.LocalPath)
				if depMod == "" {
					depMod = e.ModulePath
				}
				if err := visit(e.LocalPath, depMod); err != nil {
					return err
				}
			}
		}

		visited[currDir] = true
		return nil
	}

	if err := visit(absRoot, rootModPath); err != nil {
		return nil, err
	}

	if len(nodesByMod) == 0 {
		return nil, nil
	}

	nodes := make([]CascadeNode, 0, len(nodesByMod))
	for modPath, n := range nodesByMod {
		for dep := range depsByMod[modPath] {
			n.DependsOn = append(n.DependsOn, dep)
		}
		sort.Strings(n.DependsOn)
		nodes = append(nodes, n)
	}
	sort.Slice(nodes, func(i, j int) bool {
		return nodes[i].ModulePath < nodes[j].ModulePath
	})

	sorted, err := topologicalSort(nodes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", errReplaceCyclePrefix, err)
	}
	return sorted, nil
}

func formatChainStopError(published []publishedModule, failedName string, cause error, logPath string, remaining []CascadeNode, rootDir string) error {
	var parts []string
	if len(published) > 0 {
		var pubNames []string
		for _, p := range published {
			pubNames = append(pubNames, dependentDisplayName(p.dir)+"@"+p.tag)
		}
		parts = append(parts, "published: "+strings.Join(pubNames, ", "))
	}

	failPart := fmt.Sprintf("failed: %s (%v)", failedName, cause)
	if logPath != "" {
		failPart = fmt.Sprintf("failed: %s (%v, log: %s)", failedName, cause, logPath)
	}
	parts = append(parts, failPart)

	pending := make([]string, 0, len(remaining)+1)
	for _, n := range remaining {
		pending = append(pending, dependentDisplayName(n.Dir))
	}
	pending = append(pending, dependentDisplayName(rootDir))
	parts = append(parts, "pending: "+strings.Join(pending, " → "))

	return fmt.Errorf("%s: %s", errReplaceChainStopped, strings.Join(parts, "; "))
}

// publishReplaceChain pre-flight checks and publishes all unpublished local replace
// dependencies in topological order (leaves first) before the root module publishes.
func (g *Go) publishReplaceChain(message string, skipTests, skipRace, skipVerify bool, searchPath string) ([]publishedModule, error) {
	nodes, err := buildUnpublishedReplaceGraph(g.rootDir)
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return nil, nil
	}

	names := make([]string, 0, len(nodes)+1)
	for _, n := range nodes {
		names = append(names, dependentDisplayName(n.Dir))
	}
	names = append(names, dependentDisplayName(g.rootDir))
	g.consoleOutput("📋 Publish order: " + strings.Join(names, " → "))

	var published []publishedModule
	for i, node := range nodes {
		depName := dependentDisplayName(node.Dir)

		depGit, err := gitmod.NewGit()
		if err != nil {
			return published, formatChainStopError(published, depName, err, "", nodes[i+1:], g.rootDir)
		}
		depGit.SetRootDir(node.Dir)

		depHandler, err := NewGo(depGit)
		if err != nil {
			return published, formatChainStopError(published, depName, err, "", nodes[i+1:], g.rootDir)
		}
		depHandler.SetRootDir(node.Dir)
		depHandler.SetBackup(&MockDevBackup{})
		depHandler.sumdb = g.sumdb
		depHandler.retryDelay = g.retryDelay
		depHandler.retryAttempts = g.retryAttempts
		depHandler.isChainDependency = true

		var captured strings.Builder
		depHandler.SetConsoleOutput(func(s string) {
			captured.WriteString(s)
			captured.WriteByte('\n')
		})

		var tag string
		hasPending, _ := depGit.HasPendingChanges()
		existingTag := depHandler.headTag()
		if !hasPending && existingTag != "" {
			if _, err := depGit.PushWithTags(existingTag); err != nil {
				return published, formatChainStopError(published, depName, err, "", nodes[i+1:], g.rootDir)
			}
			tag = existingTag
		} else {
			if reason, logPath, ok := loadGateFailure(node.Dir); ok {
				g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (cached, log: %s)", depName, reason, logPath))
				return published, formatChainStopError(published, depName, fmt.Errorf("%s", reason), logPath, nodes[i+1:], g.rootDir)
			}
			res, err := depHandler.Push(message, "", skipTests, skipRace, true, true, false, skipVerify, searchPath)
			if err != nil {
				logContent := captured.String() + "\n" + err.Error()
				logPath := writeGateLog(depName, logContent)
				reason := extractFirstFailure(logContent)
				recordGateFailure(node.Dir, reason, logPath)
				g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (log: %s)", depName, reason, logPath))
				return published, formatChainStopError(published, depName, err, logPath, nodes[i+1:], g.rootDir)
			}
			clearGateFailure(node.Dir)
			tag = res.Tag
		}

		if tag != "" {
			if err := g.WaitForVersionAvailable(node.ModulePath, tag); err != nil {
				return published, formatChainStopError(published, depName, err, "", nodes[i+1:], g.rootDir)
			}
		}

		published = append(published, publishedModule{
			dir:        node.Dir,
			modulePath: node.ModulePath,
			tag:        tag,
		})
		g.consoleOutput(fmt.Sprintf("📦 %s → %s ✅", depName, tag))
	}

	return published, nil
}
