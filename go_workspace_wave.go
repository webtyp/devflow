package devflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"webtyp.com/command"
	gitmod "webtyp.com/git"
	"webtyp.com/modfind"
)

func gitRepoTopLevel(dir string) (string, bool) {
	out, err := command.RunInDir(dir, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return "", false
	}
	trimmed := strings.TrimSpace(out)
	if trimmed == "" {
		return "", false
	}
	return filepath.Clean(trimmed), true
}

func (g *Go) buildWorkspacePublishWave(rootDir, searchPath string) (levels [][]CascadeNode, skippedActive []string, skippedBroken []string, err error) {
	absRoot, err := filepath.Abs(rootDir)
	if err != nil {
		return nil, nil, nil, err
	}
	absRoot = filepath.Clean(absRoot)

	repoModByDir := make(map[string]string)
	if searchPath != "" {
		mods, err := modfind.WorkspaceModules(searchPath)
		if err != nil {
			return nil, nil, nil, err
		}
		for _, m := range mods {
			cleanDir := filepath.Clean(m.Dir)
			top, ok := gitRepoTopLevel(cleanDir)
			if !ok || cleanDir != top {
				continue
			}
			modPath := m.Path
			if modPath == "" {
				modPath, _ = modulePathOf(cleanDir)
			}
			if modPath != "" {
				repoModByDir[cleanDir] = modPath
			}
		}
	}

	if _, ok := repoModByDir[absRoot]; !ok {
		if _, statErr := os.Stat(filepath.Join(absRoot, "go.mod")); statErr == nil {
			if modPath, _ := modulePathOf(absRoot); modPath != "" {
				repoModByDir[absRoot] = modPath
			}
		}
	}

	repoDirs := make([]string, 0, len(repoModByDir))
	for dir := range repoModByDir {
		repoDirs = append(repoDirs, dir)
	}
	sort.Strings(repoDirs)

	waveNodes := make(map[string]CascadeNode)
	for _, repoDir := range repoDirs {
		modPath := repoModByDir[repoDir]

		replaces, err := directExternalReplaces(repoDir)
		if err != nil {
			if repoDir == absRoot {
				return nil, nil, nil, err
			}
			skippedBroken = append(skippedBroken, fmt.Sprintf("%s (%v)", dependentDisplayName(repoDir), err))
			continue
		}
		_, why := publishedTag(repoDir)
		if why == "" && len(replaces) == 0 {
			continue
		}

		if repoDir != absRoot && CodejobPhaseOf(repoDir) == PhaseRunning {
			skippedActive = append(skippedActive, dependentDisplayName(repoDir))
			continue
		}

		brokenReplace := ""
		for _, e := range replaces {
			if _, statErr := os.Stat(filepath.Join(e.LocalPath, "go.mod")); statErr != nil {
				if repoDir == absRoot {
					return nil, nil, nil, fmt.Errorf("%s: %s => %s", errReplaceTargetMissing, e.ModulePath, e.LocalPath)
				}
				brokenReplace = fmt.Sprintf("%s: %s => %s", errReplaceTargetMissing, e.ModulePath, e.LocalPath)
				break
			}
		}
		if brokenReplace != "" {
			skippedBroken = append(skippedBroken, fmt.Sprintf("%s (%s)", dependentDisplayName(repoDir), brokenReplace))
			continue
		}

		waveNodes[modPath] = CascadeNode{
			Dir:        repoDir,
			ModulePath: modPath,
		}
	}

	if len(waveNodes) == 0 {
		return nil, skippedActive, skippedBroken, nil
	}

	nodes := make([]CascadeNode, 0, len(waveNodes))
	for modPath, node := range waveNodes {
		depSet := make(map[string]bool)
		for _, dir := range append([]string{node.Dir}, findSubModuleDirs(node.Dir)...) {
			if deps, depErr := g.getModuleDependencies(dir); depErr == nil {
				for _, dep := range deps {
					if dep != modPath {
						if _, ok := waveNodes[dep]; ok {
							depSet[dep] = true
						}
					}
				}
			}
		}
		if replaces, err := directExternalReplaces(node.Dir); err == nil {
			for _, e := range replaces {
				if e.ModulePath != modPath {
					if _, ok := waveNodes[e.ModulePath]; ok {
						depSet[e.ModulePath] = true
					}
				}
			}
		}
		for dep := range depSet {
			node.DependsOn = append(node.DependsOn, dep)
		}
		sort.Strings(node.DependsOn)
		nodes = append(nodes, node)
	}

	levels, err = topologicalLevels(nodes)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("%s: %w", errReplaceCyclePrefix, err)
	}
	return levels, skippedActive, skippedBroken, nil
}

type waveNodeResult struct {
	published *publishedModule
	failed    string
	blocked   string
	isRoot    bool
	rootTag   string
}

func (g *Go) publishWorkspaceWave(message string, skipTests, skipRace, skipVerify bool, searchPath string) (published []publishedModule, failed []string, blocked []string, rootTag string, err error) {
	levels, skippedActive, skippedBroken, err := g.buildWorkspacePublishWave(g.rootDir, searchPath)
	if err != nil {
		return nil, nil, nil, "", err
	}

	for _, name := range skippedActive {
		g.consoleOutput(fmt.Sprintf("⏭ %s (codejob session active)", name))
	}
	for _, entry := range skippedBroken {
		g.consoleOutput(fmt.Sprintf("⏭ %s", entry))
	}

	total := 0
	hasWaveDependents := make(map[string]bool)
	for _, level := range levels {
		total += len(level)
		for _, node := range level {
			for _, dep := range node.DependsOn {
				hasWaveDependents[dep] = true
			}
		}
	}
	if total == 0 {
		return nil, nil, nil, "", nil
	}

	workers := GoTestHostSlots()
	g.consoleOutput(fmt.Sprintf("📋 Workspace wave: %d repos in %d levels (workers: %d)", total, len(levels), workers))

	absRoot, _ := filepath.Abs(g.rootDir)
	absRoot = filepath.Clean(absRoot)

	var mu sync.Mutex
	failedByMod := make(map[string]string)

	for _, level := range levels {
		results := make([]waveNodeResult, len(level))
		sem := make(chan struct{}, min(len(level), workers))
		var wg sync.WaitGroup

		for idx, node := range level {
			wg.Add(1)
			go func(idx int, node CascadeNode) {
				defer wg.Done()
				sem <- struct{}{}
				defer func() { <-sem }()

				depName := dependentDisplayName(node.Dir)
				replaces, _ := directExternalReplaces(node.Dir)
				replaceSet := make(map[string]bool, len(replaces))
				for _, r := range replaces {
					replaceSet[r.ModulePath] = true
				}

				mu.Lock()
				var failedDep string
				for _, dep := range node.DependsOn {
					if !replaceSet[dep] {
						continue
					}
					if _, bad := failedByMod[dep]; bad {
						failedDep = dep
						break
					}
				}
				if failedDep != "" {
					failedByMod[node.ModulePath] = failedDep
					mu.Unlock()
					g.consoleOutput(fmt.Sprintf("📦 %s → skipped (upstream failed: %s) ⏭", depName, failedDep))
					results[idx] = waveNodeResult{blocked: depName}
					return
				}
				mu.Unlock()

				isRoot := filepath.Clean(node.Dir) == absRoot
				var depGit gitmod.GitClient
				if isRoot && g.git != nil {
					depGit = g.git
				} else {
					realGit, gitErr := gitmod.NewGit()
					if gitErr != nil {
						mu.Lock()
						failedByMod[node.ModulePath] = depName
						mu.Unlock()
						g.consoleOutput(fmt.Sprintf("📦 %s → %v ❌", depName, gitErr))
						results[idx] = waveNodeResult{failed: depName}
						return
					}
					realGit.SetRootDir(node.Dir)
					depGit = realGit
				}

				depHandler, handlerErr := NewGo(depGit)
				if handlerErr != nil {
					mu.Lock()
					failedByMod[node.ModulePath] = depName
					mu.Unlock()
					g.consoleOutput(fmt.Sprintf("📦 %s → %v ❌", depName, handlerErr))
					results[idx] = waveNodeResult{failed: depName}
					return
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
				if !hasPending && existingTag != "" && len(replaces) == 0 {
					if _, pushErr := depGit.PushWithTags(existingTag); pushErr != nil {
						logContent := captured.String() + "\n" + pushErr.Error()
						logPath := writeGateLog(depName, logContent)
						mu.Lock()
						failedByMod[node.ModulePath] = depName
						mu.Unlock()
						g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (log: %s)", depName, extractFirstFailure(logContent), logPath))
						results[idx] = waveNodeResult{failed: fmt.Sprintf("%s (log: %s)", depName, logPath)}
						return
					}
					tag = existingTag
				} else {
					if reason, logPath, ok := loadGateFailure(node.Dir); ok {
						mu.Lock()
						failedByMod[node.ModulePath] = depName
						mu.Unlock()
						g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (cached, log: %s)", depName, reason, logPath))
						results[idx] = waveNodeResult{failed: fmt.Sprintf("%s (log: %s)", depName, logPath)}
						return
					}
					res, pushErr := depHandler.Push(message, "", skipTests, skipRace, true, true, false, skipVerify, searchPath)
					if pushErr != nil {
						logContent := captured.String() + "\n" + pushErr.Error()
						logPath := writeGateLog(depName, logContent)
						reason := extractFirstFailure(logContent)
						recordGateFailure(node.Dir, reason, logPath)
						mu.Lock()
						failedByMod[node.ModulePath] = depName
						mu.Unlock()
						g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (log: %s)", depName, reason, logPath))
						results[idx] = waveNodeResult{failed: fmt.Sprintf("%s (log: %s)", depName, logPath)}
						return
					}
					clearGateFailure(node.Dir)
					tag = res.Tag
				}

				if tag != "" && hasWaveDependents[node.ModulePath] {
					if waitErr := g.WaitForVersionAvailable(node.ModulePath, tag); waitErr != nil {
						logContent := captured.String() + "\n" + waitErr.Error()
						logPath := writeGateLog(depName, logContent)
						mu.Lock()
						failedByMod[node.ModulePath] = depName
						mu.Unlock()
						g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (log: %s)", depName, extractFirstFailure(logContent), logPath))
						results[idx] = waveNodeResult{failed: fmt.Sprintf("%s (log: %s)", depName, logPath)}
						return
					}
				}

				g.consoleOutput(fmt.Sprintf("📦 %s → %s ✅", depName, tag))
				results[idx] = waveNodeResult{
					published: &publishedModule{
						dir:        node.Dir,
						modulePath: node.ModulePath,
						tag:        tag,
					},
					isRoot:  isRoot,
					rootTag: tag,
				}
			}(idx, node)
		}

		wg.Wait()

		for _, r := range results {
			if r.published != nil {
				published = append(published, *r.published)
			}
			if r.isRoot && r.rootTag != "" {
				rootTag = r.rootTag
			}
			if r.failed != "" {
				failed = append(failed, r.failed)
			}
			if r.blocked != "" {
				blocked = append(blocked, r.blocked)
			}
		}
	}

	return published, failed, blocked, rootTag, nil
}
