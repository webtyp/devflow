package devflow

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	gitmod "webtyp.com/git"

	"webtyp.com/modfind"
)

const (
	MaxCascadeDepth          = 10
	cascadeMinNetworkWorkers = 4
	cascadeMaxNetworkWorkers = 16
)

// cascadeNetworkWorkers returns the worker pool size for cascade I/O operations
// (WaitForVersionAvailable, go get, go mod tidy, git push), decoupled from GoTestHostSlots()
// so network-bound work keeps moving while gotest processes self-throttle via AcquireGoTestSlot.
func cascadeNetworkWorkers() int {
	n := GoTestHostSlots() * 2
	if n < cascadeMinNetworkWorkers {
		n = cascadeMinNetworkWorkers
	}
	if n > cascadeMaxNetworkWorkers {
		n = cascadeMaxNetworkWorkers
	}
	return n
}

const detailNoBumps = "no upstream bumps"

// CascadeNode represents a module in the dependency graph
type CascadeNode struct {
	Dir        string
	ModulePath string
	DependsOn  []string // List of ModulePaths this node depends on *within the cascade*
}

// CascadeEntry represents the result for a single module in the cascade
type CascadeEntry struct {
	ModulePath string
	Status     string
	Detail     string
}

// CascadeOutcome is the typed result of processing one node. It replaces the
// previous convention of encoding the status inside a free-form string.
type CascadeOutcome struct {
	Status  string // CascadeStatusPublished | CascadeStatusDepsOnly | CascadeStatusLocal | CascadeStatusSkipped
	Version string // set only when Status == CascadeStatusPublished
	Reason  string // human-readable, e.g. "codejob session active"
}

// CascadeReport contains the full report of the cascade execution
type CascadeReport struct {
	Entries []CascadeEntry
}

// CascadeProcessFn is the signature for the function that processes a single node
type CascadeProcessFn func(node CascadeNode, bumps []gitmod.DepBump, rootCause string) (CascadeOutcome, error)

// cascadeProcessFn stores the current processor
var cascadeProcessFn CascadeProcessFn

// SetCascadeProcessFn sets the function used to process each node in the cascade.
// This is used to inject mocks in tests.
func (g *Go) SetCascadeProcessFn(fn CascadeProcessFn) {
	cascadeProcessFn = fn
}

// BuildDependentGraph finds all modules that transitively depend on rootModule.
// It returns them in topological order.
func (g *Go) BuildDependentGraph(rootModule, searchPath string) ([]CascadeNode, error) {
	absRoot, _ := filepath.Abs(g.rootDir)
	return g.buildDependentGraphForRoots(
		map[string]bool{rootModule: true},
		map[string]bool{absRoot: true},
		searchPath,
	)
}

func (g *Go) buildDependentGraphForRoots(rootModules map[string]bool, excludeDirs map[string]bool, searchPath string) ([]CascadeNode, error) {
	// 1. Find all modules in searchPath outside excludeDirs
	allModules, err := g.findAllModulesExcluding(searchPath, excludeDirs)
	if err != nil {
		return nil, err
	}

	// 2. Build adjacency list of who depends on whom
	// dependsOn[A] = [B, C] means A depends on B and C
	dependsOn := make(map[string][]string)
	moduleToDir := make(map[string]string)

	for dir, modPath := range allModules {
		if rootModules[modPath] {
			continue
		}
		moduleToDir[modPath] = dir
		deps, err := g.getModuleDependencies(dir)
		if err != nil {
			continue // Skip broken modules
		}
		dependsOn[modPath] = deps
	}

	// 3. Find transitive closure of dependents starting from rootModules
	// dependentsOf[A] = [B, C] means B and C depend on A
	dependentsOf := make(map[string][]string)
	for mod, deps := range dependsOn {
		for _, dep := range deps {
			dependentsOf[dep] = append(dependentsOf[dep], mod)
		}
	}

	visited := make(map[string]bool)
	var transitive []string
	var collect func(string, int) error
	collect = func(m string, depth int) error {
		if depth > MaxCascadeDepth {
			return fmt.Errorf("MaxCascadeDepth exceeded")
		}
		for _, dep := range dependentsOf[m] {
			if !visited[dep] && !rootModules[dep] {
				visited[dep] = true
				transitive = append(transitive, dep)
				if err := collect(dep, depth+1); err != nil {
					return err
				}
			}
		}
		return nil
	}

	rootKeys := make([]string, 0, len(rootModules))
	for m := range rootModules {
		rootKeys = append(rootKeys, m)
	}
	sort.Strings(rootKeys)
	for _, m := range rootKeys {
		if err := collect(m, 0); err != nil {
			return nil, err
		}
	}

	// A dependent's test submodule (a direct child directory with its own go.mod)
	// is tidied by its parent's UpdateDependentModule, so when the parent is in
	// the wave the submodule is not a node of its own: processing it twice makes
	// two identical commits and a failed push.
	transitive = foldChildSubmodules(transitive, moduleToDir)

	// 4. Topological sort of the transitive set
	// We only care about dependencies WITHIN the transitive set + rootModules
	inSet := make(map[string]bool, len(transitive)+len(rootModules))
	for _, m := range transitive {
		inSet[m] = true
	}
	for m := range rootModules {
		inSet[m] = true
	}

	// Build nodes for the sort
	var nodes []CascadeNode
	for _, m := range transitive {
		var depsInSet []string
		for _, d := range dependsOn[m] {
			if inSet[d] {
				depsInSet = append(depsInSet, d)
			}
		}
		nodes = append(nodes, CascadeNode{
			Dir:        moduleToDir[m],
			ModulePath: m,
			DependsOn:  depsInSet,
		})
	}

	sorted, err := topologicalSort(nodes)
	if err != nil {
		return nil, err
	}

	return sorted, nil
}

func topologicalLevels(nodes []CascadeNode) ([][]CascadeNode, error) {
	nodeMap := make(map[string]CascadeNode, len(nodes))
	for _, n := range nodes {
		nodeMap[n.ModulePath] = n
	}

	inDegree := make(map[string]int, len(nodes))
	for _, n := range nodes {
		for _, dep := range n.DependsOn {
			if _, ok := nodeMap[dep]; ok {
				inDegree[n.ModulePath]++
			}
		}
	}

	var queue []string
	for _, n := range nodes {
		if inDegree[n.ModulePath] == 0 {
			queue = append(queue, n.ModulePath)
		}
	}
	sort.Strings(queue)

	var levels [][]CascadeNode
	emitted := 0
	for len(queue) > 0 {
		level := make([]CascadeNode, 0, len(queue))
		var nextQueue []string
		for _, u := range queue {
			level = append(level, nodeMap[u])
			emitted++

			for _, v := range nodes {
				isDependent := false
				for _, d := range v.DependsOn {
					if d == u {
						isDependent = true
						break
					}
				}
				if isDependent {
					inDegree[v.ModulePath]--
					if inDegree[v.ModulePath] == 0 {
						nextQueue = append(nextQueue, v.ModulePath)
					}
				}
			}
		}
		sort.Strings(nextQueue)
		levels = append(levels, level)
		queue = nextQueue
	}

	if emitted != len(nodes) {
		return nil, fmt.Errorf("cycle detected in dependency graph")
	}

	return levels, nil
}

func topologicalSort(nodes []CascadeNode) ([]CascadeNode, error) {
	levels, err := topologicalLevels(nodes)
	if err != nil {
		return nil, err
	}
	result := make([]CascadeNode, 0, len(nodes))
	for _, level := range levels {
		result = append(result, level...)
	}
	return result, nil
}

// RunCascade executes the topological cascade
func (g *Go) RunCascade(rootModule, rootVersion, rootCause, searchPath string) CascadeReport {
	absRoot, _ := filepath.Abs(g.rootDir)
	return g.runCascadeWave(
		map[string]string{rootModule: rootVersion},
		map[string]bool{absRoot: true},
		rootCause,
		searchPath,
	)
}

func (g *Go) runCascadeWave(roots map[string]string, excludeDirs map[string]bool, rootCause, searchPath string) CascadeReport {
	rootSet := make(map[string]bool, len(roots))
	rootKeys := make([]string, 0, len(roots))
	for m := range roots {
		rootSet[m] = true
		rootKeys = append(rootKeys, m)
	}
	sort.Strings(rootKeys)

	nodes, err := g.buildDependentGraphForRoots(rootSet, excludeDirs, searchPath)
	if err != nil {
		firstRoot := ""
		if len(rootKeys) > 0 {
			firstRoot = rootKeys[0]
		}
		return CascadeReport{Entries: []CascadeEntry{{ModulePath: firstRoot, Status: CascadeStatusFailed, Detail: err.Error()}}}
	}

	if len(nodes) == 0 {
		return CascadeReport{}
	}

	report := g.walkDependencyOrder("Cascade", nodes, roots, rootCause, waveBumps, g.defaultCascadeProcessor)
	g.printCascadeReport(report)
	return report
}

// bumpsFunc says which dependencies a node moves to, given the versions known when its turn comes.
type bumpsFunc func(node CascadeNode, versions map[string]string) ([]gitmod.DepBump, error)

// waveBumps moves a node to what this wave has published of its dependencies.
func waveBumps(node CascadeNode, versions map[string]string) ([]gitmod.DepBump, error) {
	var bumps []gitmod.DepBump
	for _, dep := range node.DependsOn {
		if ver := versions[dep]; ver != "" {
			bumps = append(bumps, gitmod.DepBump{ModulePath: dep, NewVersion: ver})
		}
	}
	return bumps, nil
}

// walkDependencyOrder processes each node once, after every node it depends on, as many at a time as the machine
// allows. A node that publishes adds its new version to what the nodes after it receive.
func (g *Go) walkDependencyOrder(title string, nodes []CascadeNode, roots map[string]string, rootCause string, bumpsFor bumpsFunc, process CascadeProcessFn) CascadeReport {
	workers := min(len(nodes), cascadeNetworkWorkers())
	g.consoleOutput(fmt.Sprintf("🚀 %s: %d modules in dependency order (workers: %d)", title, len(nodes), workers))

	// Use default processor if none set
	processor := cascadeProcessFn
	if processor == nil {
		processor = process
	}

	// Build DAG ready-queue structures preserving deterministic topological order in report.Entries.
	nodeIndex := make(map[string]int, len(nodes))
	nodeByPath := make(map[string]CascadeNode, len(nodes))
	remaining := make(map[string]int, len(nodes))
	dependents := make(map[string][]string, len(nodes))
	for i, n := range nodes {
		nodeIndex[n.ModulePath] = i
		nodeByPath[n.ModulePath] = n
	}
	for _, n := range nodes {
		for _, dep := range n.DependsOn {
			if _, ok := nodeByPath[dep]; ok {
				remaining[n.ModulePath]++
				dependents[dep] = append(dependents[dep], n.ModulePath)
			}
		}
	}

	var (
		mu                sync.Mutex
		cond              = sync.NewCond(&mu)
		ready             []CascadeNode
		pending           = len(nodes)
		entries           = make([]CascadeEntry, len(nodes))
		publishedVersions = make(map[string]string, len(roots))
	)
	for m, v := range roots {
		publishedVersions[m] = v
	}
	for _, n := range nodes {
		if remaining[n.ModulePath] == 0 {
			ready = append(ready, n)
		}
	}

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				mu.Lock()
				for len(ready) == 0 && pending > 0 {
					cond.Wait()
				}
				if len(ready) == 0 && pending == 0 {
					mu.Unlock()
					return
				}
				node := ready[0]
				ready = ready[1:]

				versions := make(map[string]string, len(node.DependsOn))
				for m, v := range publishedVersions {
					versions[m] = v
				}
				mu.Unlock()

				bumps, bumpsErr := bumpsFor(node, versions)

				var entry CascadeEntry
				var pubVer string
				if bumpsErr != nil {
					entry = CascadeEntry{ModulePath: node.ModulePath, Status: CascadeStatusFailed, Detail: bumpsErr.Error()}
				} else if len(bumps) == 0 {
					entry = CascadeEntry{ModulePath: node.ModulePath, Status: CascadeStatusSkipped, Detail: detailNoBumps}
				} else {
					outcome, procErr := processor(node, bumps, rootCause)
					if procErr != nil {
						entry = CascadeEntry{ModulePath: node.ModulePath, Status: CascadeStatusFailed, Detail: procErr.Error()}
						mu.Lock()
						g.recordCascadeFailuresForNode(node, bumps, procErr)
						mu.Unlock()
					} else {
						if outcome.Status == CascadeStatusPublished || outcome.Reason == "already up-to-date" {
							mu.Lock()
							g.clearCascadeFailuresForNode(node, bumps)
							mu.Unlock()
						}
						detail := outcome.Reason
						if outcome.Status == CascadeStatusPublished {
							detail = outcome.Version
							pubVer = outcome.Version
						}
						entry = CascadeEntry{
							ModulePath: node.ModulePath,
							Status:     outcome.Status,
							Detail:     detail,
						}
					}
				}

				mu.Lock()
				if pubVer != "" {
					publishedVersions[node.ModulePath] = pubVer
				}
				entries[nodeIndex[node.ModulePath]] = entry
				pending--
				for _, depPath := range dependents[node.ModulePath] {
					remaining[depPath]--
					if remaining[depPath] == 0 {
						ready = append(ready, nodeByPath[depPath])
					}
				}
				cond.Broadcast()
				mu.Unlock()
			}
		}()
	}

	wg.Wait()
	return CascadeReport{Entries: entries}
}

func (g *Go) defaultCascadeProcessor(node CascadeNode, bumps []gitmod.DepBump, rootCause string) (CascadeOutcome, error) {
	for _, b := range bumps {
		if err := g.WaitForVersionAvailable(b.ModulePath, b.NewVersion); err != nil {
			return CascadeOutcome{}, err
		}
	}
	return g.UpdateDependentModule(node.Dir, bumps, rootCause)
}

// cascade moves every module that depends on modulePath, directly or through another one, to version, in dependency order.
func (g *Go) cascade(modulePath, version, searchPath string) error {
	report := g.RunCascade(modulePath, version, "", searchPath)
	for _, e := range report.Entries {
		if e.ModulePath == modulePath && e.Status == CascadeStatusFailed {
			return fmt.Errorf("%s", e.Detail) // the graph itself could not be built
		}
	}
	return nil
}

func (g *Go) printCascadeReport(report CascadeReport) {
	if len(report.Entries) == 0 {
		return
	}
	g.consoleOutput("\nCascade report:")
	g.consoleOutput("--------------------------------------------------")
	for _, e := range report.Entries {
		icon := "✅"
		switch e.Status {
		case CascadeStatusFailed:
			icon = "❌"
		case CascadeStatusSkipped:
			icon = "⏭"
		case CascadeStatusDepsOnly, CascadeStatusLocal:
			icon = "⚠"
		}
		g.consoleOutput(fmt.Sprintf("%s %-30s %-10s %s", icon, e.ModulePath, e.Status, e.Detail))
	}
	g.consoleOutput("--------------------------------------------------")
}

// findAllModulesExcluding finds all go.mod files in searchPath outside excludeDirs.
func (g *Go) findAllModulesExcluding(searchPath string, excludeDirs map[string]bool) (map[string]string, error) {
	mods, err := modfind.WorkspaceModules(searchPath)
	if err != nil {
		return nil, err
	}
	sep := string(filepath.Separator)
	modules := make(map[string]string, len(mods))
	for _, m := range mods {
		absDir, _ := filepath.Abs(m.Dir)
		excluded := false
		for exDir := range excludeDirs {
			if exDir == "" {
				continue
			}
			if absDir == exDir || strings.HasPrefix(absDir, exDir+sep) {
				excluded = true
				break
			}
		}
		if excluded {
			continue
		}
		modules[m.Dir] = m.Path
	}
	return modules, nil
}

func (g *Go) getModuleDependencies(dir string) ([]string, error) {
	data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
	if err != nil {
		return nil, err
	}

	var deps []string
	lines := strings.Split(string(data), "\n")
	inBlock := false
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "require (" {
			inBlock = true
			continue
		}
		if inBlock && line == ")" {
			inBlock = false
			continue
		}
		if inBlock {
			parts := strings.Fields(line)
			if len(parts) >= 1 {
				deps = append(deps, parts[0])
			}
			continue
		}
		if strings.HasPrefix(line, "require ") {
			parts := strings.Fields(strings.TrimPrefix(line, "require "))
			if len(parts) >= 1 {
				deps = append(deps, parts[0])
			}
		}
	}
	return deps, nil
}

// foldChildSubmodules drops every module whose directory's parent is the
// directory of another module in mods.
func foldChildSubmodules(mods []string, moduleToDir map[string]string) []string {
	dirs := make(map[string]bool, len(mods))
	for _, m := range mods {
		dirs[filepath.Clean(moduleToDir[m])] = true
	}
	kept := mods[:0:0]
	for _, m := range mods {
		if dirs[filepath.Dir(filepath.Clean(moduleToDir[m]))] {
			continue
		}
		kept = append(kept, m)
	}
	return kept
}
