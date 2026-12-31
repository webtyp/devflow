package devflow

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
	"webtyp.com/command"

	gitmod "webtyp.com/git"
	"webtyp.com/modfind"
)

// errServerRelease prefixes the error of a release to the server that failed after the tag was pushed.
const errServerRelease = "release to the server failed for"

// Go handler for Go operations
type Go struct {
	rootDir               string
	git                   gitmod.GitClient // Interface for better testing
	log                   func(...any)
	consoleOutput         func(string) // output for ConsoleFilter (fmt.Println by default)
	backup                BackupRunner
	retryDelay            time.Duration
	retryAttempts         int
	extraPublishObjectors []gitmod.PublishObjector
	useTinygo             bool
	sumdb                 gitmod.SumDBClient
	cascadeLedger         string
	isCascadeDependent    bool
	isChainDependency     bool
	keepReplaces          bool                                 // publish with a local replace of an unpublished module (gopush --keep-replaces)
	workspaceWave         bool                                 // opt-in: publish all unpublished repos in workspace (gopush --workspace)
	serverCheck           func(rootDir string) error           // before the tag (cmd/gopush: deployment.CheckServer)
	serverRelease         func(rootDir string) (string, error) // D37: after the tag is pushed (cmd/gopush: deployment.ReleaseToServer)
	verifiedMu            sync.Mutex
	verifiedVersions      map[string]bool
}

func (g *Go) headTagged() bool {
	if g.rootDir == "" {
		return true
	}
	return g.headTag() != ""
}

// headTag is the root semver tag pointing at HEAD (ignoring submodule tags like stories/vX.Y.Z),
// or "" when HEAD has none.
func (g *Go) headTag() string {
	var fallback string
	for _, t := range g.headTags() {
		if strings.Contains(t, "/") {
			continue
		}
		if strings.HasPrefix(t, "v") {
			return t
		}
		if fallback == "" {
			fallback = t
		}
	}
	return fallback
}

// GoVersion reads the Go version from the go.mod file in the current directory.
// It returns the version string (e.g., "1.18") or an empty string if not found.
func (g *Go) GoVersion() (string, error) {
	data, err := os.ReadFile(filepath.Join(g.rootDir, "go.mod"))
	if err != nil {
		return "", err
	}

	re := regexp.MustCompile(`(?m)^go\s+(\d+\.\d+)`)
	matches := re.FindStringSubmatch(string(data))
	if len(matches) > 1 {
		return matches[1], nil
	}

	return "", nil
}

// CodejobPhaseOf reports the current codejob phase for the given directory.
func CodejobPhaseOf(dir string) CodejobPhase {
	meta, err := ReadPlanMeta(filepath.Join(dir, DefaultIssuePromptPath))
	if err != nil {
		return ""
	}
	switch strings.ToLower(meta.Status) {
	case "running":
		return PhaseRunning
	case "reviewing":
		return PhaseRunning
	case "review":
		return PhaseReview
	default:
		return ""
	}
}

// CascadeStatus constants represent the possible outcomes of a module update in a cascade.
const (
	CascadeStatusPublished = "published"
	CascadeStatusDepsOnly  = "deps only"
	// CascadeStatusLocal: the dependent's go.mod/go.sum carried the developer's own uncommitted edits,
	// so the bump is written into the working tree beside them and nothing is committed: it is
	// published with that work, never left behind.
	CascadeStatusLocal   = "updated locally"
	CascadeStatusSkipped = "skipped"
	CascadeStatusFailed  = "failed"
)

// NewGo creates a new Go handler and verifies Go installation
func NewGo(gitHandler gitmod.GitClient) (*Go, error) {
	// Verify go installation
	if _, err := command.Run("go", "version"); err != nil {
		return nil, fmt.Errorf("go is not installed or not in PATH: %w", err)
	}

	return &Go{
		rootDir:       ".",
		git:           gitHandler,
		backup:        NewDevBackup(),
		log:           func(...any) {},                   // default no-op
		consoleOutput: func(s string) { fmt.Println(s) }, // real-time test output
		retryDelay:    5 * time.Second,
		retryAttempts: 3,
	}, nil
}

// SetRetryConfig sets the retry configuration for network operations
// SetWorkspaceWave enables publishing all unpublished repos across the workspace in one wave.
// SetServerCheck sets what Push asks before it tests, tags or pushes anything; an error stops it.
// Example (cmd/gopush): goHandler.SetServerCheck(deployment.CheckServer(logger))
func (g *Go) SetServerCheck(fn func(rootDir string) error) { g.serverCheck = fn }

// SetServerRelease sets what Push runs in the published project once its tag is pushed — never in a cascade
// dependent or a replace-chain dependency: it releases that tag to the app's server and returns one summary line.
// Example (cmd/gopush): goHandler.SetServerRelease(deployment.ReleaseToServer)
func (g *Go) SetServerRelease(fn func(rootDir string) (string, error)) { g.serverRelease = fn }

func (g *Go) SetWorkspaceWave(enabled bool) {
	g.workspaceWave = enabled
}

func (g *Go) SetRetryConfig(delay time.Duration, attempts int) {
	g.retryDelay = delay
	g.retryAttempts = attempts
}

// SetRootDir sets the root directory for Go operations
func (g *Go) SetRootDir(path string) {
	g.rootDir = path
}

// SetLog sets the logger function
func (g *Go) SetLog(fn func(...any)) {
	if fn != nil {
		g.log = fn
		if g.git != nil {
			g.git.SetLog(fn)
		}
		if g.backup != nil {
			g.backup.SetLog(fn)
		}
	}
}

// SetBackup replaces the backup runner (used in tests to inject a mock).
func (g *Go) SetBackup(b BackupRunner) {
	g.backup = b
}

// SetSumDBClient enables the public-checksum-database guard before
// tagging. nil (never called) preserves the exact behavior this package
// had before this option existed.
func (g *Go) SetSumDBClient(c gitmod.SumDBClient) {
	g.sumdb = c
}

// resolveCleanTag returns a version for modulePath free of public
// checksum-db conflicts.
//
//   - candidate == "" (auto-generate): resolves via g.git.GenerateNextTag(),
//     then keeps incrementing (g.git.IncrementTag) past any version already
//     burned — no caller intent is being overridden, any higher number
//     satisfies "give me the next version".
//   - candidate != "" (explicit): if THAT exact version is burned, FAILS
//     loudly instead of silently substituting a different one — silently
//     moving v0.0.4 to v0.0.5 when the caller asked for v0.0.4 specifically
//     would be its own kind of surprise.
//
// A lookup error (network down, sum.golang.org unreachable) is treated as
// "unknown, not burned" — fails OPEN, not closed.
func (g *Go) resolveCleanTag(modulePath, candidate string) (string, error) {
	if candidate != "" {
		burned, err := g.sumdb.Lookup(modulePath, candidate)
		if err != nil {
			g.log("sumdb check skipped:", err)
			return candidate, nil
		}
		if burned {
			return "", fmt.Errorf(
				"tag %s for %s is already indexed in the public Go checksum database "+
					"with possibly different content — pick a different version",
				candidate, modulePath)
		}
		return candidate, nil
	}

	tag, err := g.git.GenerateNextTag()
	if err != nil {
		return "", err
	}
	for attempts := 0; attempts < 100; attempts++ {
		burned, err := g.sumdb.Lookup(modulePath, tag)
		if err != nil {
			g.log("sumdb check skipped:", err)
			return tag, nil
		}
		if !burned {
			return tag, nil
		}
		var incErr error
		tag, incErr = g.git.IncrementTag(tag)
		if incErr != nil {
			return "", incErr
		}
	}
	return "", fmt.Errorf("could not find a tag for %s free of public checksum-db conflicts after 100 attempts", modulePath)
}

// SetConsoleOutput sets the function for console output (used by ConsoleFilter)
func (g *Go) SetConsoleOutput(fn func(string)) {
	if fn == nil {
		g.consoleOutput = nil
		return
	}
	var mu sync.Mutex
	g.consoleOutput = func(s string) {
		mu.Lock()
		defer mu.Unlock()
		fn(s)
	}
}

// SetPublishObjectors replaces the extra publish objectors.
func (g *Go) SetPublishObjectors(objs ...gitmod.PublishObjector) { g.extraPublishObjectors = objs }

// AddPublishObjector appends an extra publish objector.
func (g *Go) AddPublishObjector(obj gitmod.PublishObjector) {
	g.extraPublishObjectors = append(g.extraPublishObjectors, obj)
}

// GetLog returns the logger function
func (g *Go) GetLog() func(...any) {
	return g.log
}

// GetGit returns the git client
func (g *Go) GetGit() gitmod.GitClient {
	return g.git
}

// ErrPushBlockedActiveCodejob is returned by Push when the repo has an active codejob
// session: publishing would move the base branch under the agent.
// ErrCascadeNoHeadTag is returned by CascadeHead when HEAD carries no tag: there is no published version to cascade.
const ErrCascadeNoHeadTag = "gopush --cascade-only: HEAD has no tag — publish it first with gopush 'message'"

// dependentsSearchPath is where dependents are looked for: searchPath, else the workspace root
// (modfind.WorkspaceRoot), else "..".
func (g *Go) dependentsSearchPath(searchPath string) string {
	if searchPath != "" {
		return searchPath
	}
	if root := modfind.WorkspaceRoot(g.rootDir); root != "" {
		return root
	}
	return ".."
}

// CascadeHead updates every dependent to the version already tagged at HEAD and publishes
// nothing of this module. It recovers a cascade that did not run: a gopush --no-cascade, or
// one interrupted before reaching its dependents.
func (g *Go) CascadeHead(searchPath string) (gitmod.PushResult, error) {
	tag := g.headTag()
	if tag == "" {
		return gitmod.PushResult{}, errors.New(ErrCascadeNoHeadTag)
	}
	modulePath, err := g.GetModulePath()
	if err != nil {
		return gitmod.PushResult{}, err
	}
	sp := g.dependentsSearchPath(searchPath)
	if err := g.cascade(modulePath, tag, sp); err != nil {
		return gitmod.PushResult{}, err
	}
	if err := g.cascadeSubmodules(modulePath, tag, sp); err != nil {
		return gitmod.PushResult{}, err
	}
	return gitmod.PushResult{Summary: "✅ Cascade of " + tag, Tag: tag}, nil
}

const ErrPushBlockedActiveCodejob = "gopush blocked: active codejob session (CODEJOB in .env) — the repo is under agent control; run 'codejob' to check status and close the loop before publishing"

// Push executes the complete workflow for Go projects
// Parameters:
//
//	message: Commit message
//	tag: Optional tag
//	skipTests: If true, skips tests
//	skipRace: If true, skips race tests
//	skipDependents: If true, skips updating dependent modules
//	skipBackup: If true, skips backup
//	skipTag: If true, skips tag generation and pushes without tags
//	searchPath: Path to search for dependent modules (default: the workspace root — see modfind.WorkspaceRoot — or ".." when there is none)
func (g *Go) Push(message, tag string, skipTests, skipRace, skipDependents, skipBackup, skipTag, skipVerify bool, searchPath string) (gitmod.PushResult, error) {
	// Validate message
	if err := gitmod.ValidateCommitMessage(message); err != nil {
		return gitmod.PushResult{}, err
	}
	message = gitmod.FormatCommitMessage(message)

	// Block push only during 'running' phase. During 'review' phase,
	// MergeAndPublish calls Push to close the loop, so blocking 'review'
	// would self-block codejob.
	if CodejobPhaseOf(g.rootDir) == PhaseRunning {
		return gitmod.PushResult{}, errors.New(ErrPushBlockedActiveCodejob)
	}

	searchPath = g.dependentsSearchPath(searchPath)

	summary := []string{}

	workspaceWave := g.workspaceWave && !skipTag && !skipDependents && tag == "" && !g.keepReplaces && !g.isChainDependency && g.ModExists()

	// 0. Early exit if nothing to push
	hasPending, _ := g.git.HasPendingChanges()
	if !hasPending && skipTag {
		return gitmod.PushResult{Summary: "Nothing to push"}, nil
	}
	if !workspaceWave && !hasPending && g.headTagged() {
		hasUnpublishedChain := false
		if !skipTag && !g.keepReplaces && !g.isChainDependency && g.ModExists() {
			nodes, err := buildUnpublishedReplaceGraph(g.rootDir)
			if err != nil {
				return gitmod.PushResult{}, err
			}
			hasUnpublishedChain = len(nodes) > 0
		}
		if !hasUnpublishedChain {
			ht := g.headTag()
			modPath, _ := g.GetModulePath()
			if len(g.missingSubmoduleTags(modPath, ht)) == 0 {
				return gitmod.PushResult{Summary: "Nothing to push"}, nil
			}
			created, err := g.publishSubmoduleTags(modPath, ht)
			if err != nil {
				return gitmod.PushResult{}, err
			}
			if !skipDependents {
				if err := g.cascadeSubmodules(modPath, ht, searchPath); err != nil {
					summary = append(summary, fmt.Sprintf("Warning: failed to scan submodule dependents: %v", err))
				}
			}
			summary = append(summary, "✅ Submodule tags: "+strings.Join(created, ", "))
			return gitmod.PushResult{Summary: strings.Join(summary, ", "), Tag: ht}, nil
		}
	}

	// UNIVERSAL: If not a Go project, skip Go-specific steps
	if !g.ModExists() {
		var res gitmod.PushResult
		var err error
		if skipTag {
			if err := g.git.Add(); err != nil {
				return gitmod.PushResult{}, fmt.Errorf("git add failed: %w", err)
			}
			committed, _ := g.git.Commit(message)
			pulled, pushErr := g.git.PushWithoutTags()
			err = pushErr
			res.Summary = "Pushed ✅"
			if pulled {
				res.Summary = "🔄 Pulled remote changes, " + res.Summary
			}
			if !committed && err == nil {
				res.Summary = "No changes to commit"
			}
		} else {
			res, err = g.git.Push(message, tag)
		}

		if !skipBackup && err == nil {
			if backupMsg, backupErr := g.backup.Run(); backupErr != nil {
				res.Summary += fmt.Sprintf(", ❌ backup failed: %v", backupErr)
			} else if backupMsg != "" {
				res.Summary += ", " + backupMsg
			}
		}
		return res, err
	}

	// 1. Verify go.mod (skip when dispatching to an agent that will fix the repo)
	if !skipVerify {
		if err := g.Verify(); err != nil {
			return gitmod.PushResult{}, fmt.Errorf("go mod verify failed: %w", err)
		}
	}

	// 1.2 Workspace wave by default: publish all unpublished workspace repos in parallel topological levels + 1 consolidated cascade
	if workspaceWave {
		published, failed, blocked, rootTag, err := g.publishWorkspaceWave(message, skipTests, skipRace, skipVerify, searchPath)
		if err != nil {
			return gitmod.PushResult{}, err
		}

		if len(published) > 0 {
			roots := make(map[string]string, len(published))
			excludeDirs := make(map[string]bool, len(published))
			for _, p := range published {
				if p.modulePath != "" && p.tag != "" {
					roots[p.modulePath] = p.tag
				}
				if p.dir != "" {
					excludeDirs[p.dir] = true
				}
				subHandler := &Go{rootDir: p.dir}
				for _, sub := range subHandler.publishableSubmodules(p.modulePath) {
					if p.tag != "" && subHandler.hasHeadTag(sub.rel+"/"+p.tag) {
						roots[sub.modulePath] = p.tag
					}
				}
			}
			g.runCascadeWave(roots, excludeDirs, message, searchPath)
		}

		if !skipBackup {
			_, _ = g.backup.Run()
			g.printAllBehindCascadeFailures()
		}

		if len(failed) > 0 {
			var pubNames []string
			for _, p := range published {
				pubNames = append(pubNames, dependentDisplayName(p.dir))
			}
			return gitmod.PushResult{}, fmt.Errorf("workspace wave partial failure: published=[%s], failed=[%s], blocked=[%s]",
				strings.Join(pubNames, ", "), strings.Join(failed, ", "), strings.Join(blocked, ", "))
		}

		if len(published) == 0 {
			if !hasPending && g.headTagged() {
				ht := g.headTag()
				modPath, _ := g.GetModulePath()
				if len(g.missingSubmoduleTags(modPath, ht)) > 0 {
					created, subErr := g.publishSubmoduleTags(modPath, ht)
					if subErr != nil {
						return gitmod.PushResult{}, subErr
					}
					if err := g.cascadeSubmodules(modPath, ht, searchPath); err != nil {
						return gitmod.PushResult{Summary: fmt.Sprintf("✅ Submodule tags: %s, Warning: failed to scan submodule dependents: %v", strings.Join(created, ", "), err), Tag: ht}, nil
					}
					return gitmod.PushResult{Summary: "✅ Submodule tags: " + strings.Join(created, ", "), Tag: ht}, nil
				}
			}
			return gitmod.PushResult{Summary: "Nothing to push"}, nil
		}

		return gitmod.PushResult{Summary: fmt.Sprintf("✅ Workspace wave: %d published", len(published)), Tag: rootTag}, nil
	}

	// 1.4 Auto-publish unpublished local replace dependencies in topological order
	var chainPublished []publishedModule
	if !skipTag && !g.keepReplaces && !g.isChainDependency {
		var err error
		chainPublished, err = g.publishReplaceChain(message, skipTests, skipRace, skipVerify, searchPath)
		if err != nil {
			return gitmod.PushResult{}, err
		}
	}

	// 1.5 A tag is about to be created: go.mod must not carry local replaces of other modules (see go_replaces.go)
	if !skipTag {
		if err := g.reconcileOwnReplaces(); err != nil {
			return gitmod.PushResult{}, err
		}
	}

	// 1.6 A version that this computer sends to the server itself is not published when the server cannot take it
	if !skipTag && g.serverCheck != nil && !g.isCascadeDependent && !g.isChainDependency {
		if err := g.serverCheck(g.rootDir); err != nil {
			return gitmod.PushResult{}, err
		}
	}

	// 2. Run tests (if not skipped)
	if !skipTests {
		testSummary, err := g.Test(TestOptions{SkipRace: skipRace})
		if err != nil {
			return gitmod.PushResult{}, fmt.Errorf("tests failed: %w", err)
		}
		summary = append(summary, testSummary)
	} else {
		summary = append(summary, "Tests skipped")
	}

	// 3. Prepare internal submodules and execute git push workflow
	var pushResult gitmod.PushResult
	var err error

	modulePath, _ := g.GetModulePath()

	if skipTag {
		if err := g.git.Add(); err != nil {
			return gitmod.PushResult{}, fmt.Errorf("git add failed: %w", err)
		}
		committed, commitErr := g.git.Commit(message)
		if commitErr != nil {
			return gitmod.PushResult{}, fmt.Errorf("git commit failed: %w", commitErr)
		}
		pulled, pushErr := g.git.PushWithoutTags()
		if pushErr != nil {
			return gitmod.PushResult{}, fmt.Errorf("push failed: %w", pushErr)
		}
		pushResult.Summary = "Pushed ✅"
		if pulled {
			pushResult.Summary = "🔄 Pulled remote changes, " + pushResult.Summary
		}
		if !committed {
			pushResult.Summary = "No changes to commit"
		}
	} else {
		resolvedTag := tag
		if g.sumdb != nil && modulePath != "" {
			var err error
			resolvedTag, err = g.resolveCleanTag(modulePath, tag)
			if err != nil {
				return gitmod.PushResult{}, err
			}
		}

		// Hoist tag computation so we can sync internal submodules BEFORE commit
		nextTag := resolvedTag
		if nextTag == "" && g.git != nil {
			var err error
			nextTag, err = g.git.GenerateNextTag()
			if err != nil {
				g.log("Warning: could not generate next tag for submodule sync:", err)
			}
		}

		if nextTag != "" && modulePath != "" {
			if err := g.syncInternalSubmodules(modulePath, nextTag); err != nil {
				g.log("Warning: failed to sync internal submodules:", err)
			}
		}

		// Phase 2: Append shortstat to commit message (keep clean message for cascade rootCause)
		commitMessage := message
		if g.git != nil {
			if stat, err := g.git.DiffShortStat(); err == nil && stat != "" {
				commitMessage = message + "\n\n" + stat
			}
		}

		pushResult, err = g.git.Push(commitMessage, resolvedTag)
		if err != nil {
			return gitmod.PushResult{}, fmt.Errorf("push workflow failed: %w", err)
		}
		if pushResult.Tag == "" && pushResult.Summary != "No changes to commit" {
			return gitmod.PushResult{}, fmt.Errorf("push completed without creating a tag (summary: %s)", pushResult.Summary)
		}
	}
	summary = append(summary, pushResult.Summary)

	// 4. Use the tag that was actually created and pushed
	createdTag := pushResult.Tag

	// 4.5 Install binaries (if cmd exists) — streamed to console, not summary
	if createdTag != "" {
		if err := g.Install(createdTag); err != nil {
			summary = append(summary, fmt.Sprintf("Warning: install failed: %v", err))
		}
	}

	// 5. Get module name
	modulePath, err = g.GetModulePath()
	if err != nil {
		summary = append(summary, fmt.Sprintf("Warning: could not get module path: %v", err))
		return gitmod.PushResult{Summary: strings.Join(summary, ", "), Tag: createdTag}, nil
	}

	// 5.5 Publish tags for nested publishable submodules (e.g. stories/vX.Y.Z)
	if createdTag != "" {
		if subTags, err := g.publishSubmoduleTags(modulePath, createdTag); err != nil {
			return gitmod.PushResult{}, err
		} else if len(subTags) > 0 {
			summary = append(summary, "✅ Submodule tags: "+strings.Join(subTags, ", "))
		}
	}

	// 5.6 D42: the repository keeps the rule that only administrators create version tags (born with gonew; given
	// back here to a repository created elsewhere or whose rule was removed)
	if createdTag != "" {
		if line := g.releaseTagsRuleLine(); line != "" {
			summary = append(summary, line)
		}
	}

	// 5.7 Release the pushed tag to the app's own server (D37)
	if createdTag != "" && g.serverRelease != nil && !g.isCascadeDependent && !g.isChainDependency {
		line, err := g.serverRelease(g.rootDir)
		if err != nil {
			return gitmod.PushResult{Summary: strings.Join(summary, ", "), Tag: createdTag}, fmt.Errorf("%s %s: %w", errServerRelease, createdTag, err)
		}
		if line != "" {
			summary = append(summary, line)
		}
	}

	// 6. Update dependent modules in a single consolidated wave (only if we have a valid tag)
	if !skipDependents && createdTag != "" {
		absRoot, _ := filepath.Abs(g.rootDir)
		roots := map[string]string{modulePath: createdTag}
		excludeDirs := map[string]bool{absRoot: true}
		for _, p := range chainPublished {
			if p.modulePath != "" && p.tag != "" {
				roots[p.modulePath] = p.tag
			}
			if p.dir != "" {
				excludeDirs[p.dir] = true
			}
		}
		for _, sub := range g.publishableSubmodules(modulePath) {
			if g.hasHeadTag(sub.rel + "/" + createdTag) {
				roots[sub.modulePath] = createdTag
			}
		}
		report := g.runCascadeWave(roots, excludeDirs, message, searchPath)
		for _, e := range report.Entries {
			if roots[e.ModulePath] != "" && e.Status == CascadeStatusFailed {
				summary = append(summary, fmt.Sprintf("Warning: failed to scan dependents: %s", e.Detail))
				break
			}
		}
	}

	// 7. Execute backup (asynchronous, non-blocking)
	if !skipBackup {
		if backupMsg, err := g.backup.Run(); err != nil {
			summary = append(summary, fmt.Sprintf("❌ backup failed to start: %v", err))
		} else if backupMsg != "" {
			summary = append(summary, backupMsg)
		}
	}

	if !g.isCascadeDependent && !skipBackup {
		g.printAllBehindCascadeFailures()
	}

	return gitmod.PushResult{Summary: strings.Join(summary, ", "), Tag: createdTag}, nil
}

// Publish satisfies the Publisher interface
func (g *Go) Publish(message, tag string, skipTests, skipRace, skipDependents, skipBackup, skipTag, skipVerify bool) (gitmod.PushResult, error) {
	return g.Push(message, tag, skipTests, skipRace, skipDependents, skipBackup, skipTag, skipVerify, "")
}

// UpdateDependentModule updates a dependent module and optionally pushes it
// This is called for each module that depends on the one we just published
// UpdateDependentModule updates a specific dependent module with multiple bumps
// It modifies go.mod to require the new versions and runs go mod tidy
// reportFail prints why a dependent could not be updated and returns the error.
// Every failing exit path of UpdateDependentModule must go through here: a
// dependent that reports nothing is indistinguishable from one that was never
// attempted, which makes the "Updating N dependents" count a lie.
func (g *Go) runGoGetWithRetry(dir, target string, attempts int, delay time.Duration) error {
	if attempts < 1 {
		attempts = 1
	}
	if delay == 0 {
		delay = 5 * time.Second
	}
	var lastErr error
	for i := 0; i < attempts; i++ {
		cmd := command.Exec("go", "get", target)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOPROXY=direct")
		out, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		lastErr = fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
		if i < attempts-1 {
			time.Sleep(delay)
		}
	}
	return lastErr
}

func (g *Go) reportFail(depName string, err error) (CascadeOutcome, error) {
	g.consoleOutput(fmt.Sprintf("📦 %s → ❌ %v", depName, err))
	return CascadeOutcome{}, err
}

// dependentDisplayName returns a name that disambiguates dependents that live
// in a subfolder with their own go.mod (e.g. "ssr/tests") from top-level
// dependents (e.g. "form"). It walks up from depDir to the nearest ".git"
// directory — the repo root — and returns the path relative to that root's
// parent. When no repo root is found (e.g. in tests without a real git repo)
// it falls back to the last path component, matching the previous behavior.
func dependentDisplayName(depDir string) string {
	dir := depDir
	for i := 0; i < 20; i++ {
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			parent := filepath.Dir(dir)
			rel, err := filepath.Rel(parent, depDir)
			if err == nil {
				return filepath.ToSlash(rel)
			}
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return filepath.Base(depDir)
}

func (g *Go) UpdateDependentModule(depDir string, bumps []gitmod.DepBump, rootCause string) (CascadeOutcome, error) {
	depName := dependentDisplayName(depDir)

	// 1. Check if go.mod exists
	modFile := filepath.Join(depDir, "go.mod")
	if _, err := os.Stat(modFile); err != nil {
		return g.reportFail(depName, fmt.Errorf("failed to load go.mod: %w", err))
	}

	// 2. Build objectors and RESOLVE ACTION BEFORE mutation
	gomod := NewGoModHandler()
	gomod.SetRootDir(depDir)

	git, err := gitmod.NewGit()
	if err != nil {
		return g.reportFail(depName, fmt.Errorf("git init failed: %w", err))
	}
	git.SetRootDir(depDir)

	var modulePaths []string
	for _, b := range bumps {
		modulePaths = append(modulePaths, b.ModulePath)
	}

	objectors := append([]gitmod.PublishObjector{gomod, git, CodeJob{}}, g.extraPublishObjectors...)
	ctx := gitmod.PublishContext{RepoDir: depDir, ModulePaths: modulePaths}
	action, reason := gitmod.ResolvePublishAction(objectors, ctx)

	if action == gitmod.ActionSkip {
		g.consoleOutput(fmt.Sprintf("📦 %s → skip (%s) ⏭", depName, reason))
		return CascadeOutcome{Status: CascadeStatusSkipped, Reason: reason}, nil
	}

	// 3. Smart Revert Logic
	success := false
	modFiles := []string{"go.mod", "go.sum"}
	for _, sub := range findSubModuleDirs(depDir) {
		rel, err := filepath.Rel(depDir, sub)
		if err != nil {
			rel = filepath.Base(sub) // Fallback
		}
		if _, err := os.Stat(filepath.Join(sub, "go.mod")); err == nil {
			modFiles = append(modFiles, filepath.Join(rel, "go.mod"))
		}
		if _, err := os.Stat(filepath.Join(sub, "go.sum")); err == nil {
			modFiles = append(modFiles, filepath.Join(rel, "go.sum"))
		}
	}

	// The developer's own uncommitted edits of go.mod/go.sum are not ours to commit: the bump is written
	// beside them in the working tree and nothing is committed (CascadeStatusLocal). A failure restores
	// the exact bytes found, edits included.
	dirty, err := uncommittedModFiles(depDir, modFiles)
	if err != nil {
		return g.reportFail(depName, fmt.Errorf("git status failed: %w", err))
	}
	localOnly := len(dirty) > 0

	// A failed attempt puts back the exact bytes it found. `git checkout --` would also discard edits that
	// were already there before this attempt began.
	snapshot, err := snapshotFiles(depDir, modFiles)
	if err != nil {
		return g.reportFail(depName, fmt.Errorf("snapshot of %s failed: %w", strings.Join(modFiles, ", "), err))
	}
	release := holdSnapshot(snapshot)
	defer func() {
		defer release()
		if !success {
			for _, f := range snapshot {
				if err := f.restore(); err != nil {
					g.consoleOutput(fmt.Sprintf("📦 %s → ❌ could not restore %s: %v", depName, f.path, err))
				}
			}
		}
	}()

	// 4. Check if already up-to-date AND no replace to remove
	// A nested module (tests/go.mod, stories/go.mod) may carry the same local replace as the root: it is dropped
	// with it, and that module is moved to the new version too.
	var subMods []*GoModHandler
	for _, sub := range findSubModuleDirs(depDir) {
		h := NewGoModHandler()
		h.SetRootDir(sub)
		subMods = append(subMods, h)
	}
	anyChange := false
	for _, bump := range bumps {
		canRemove := gomod.RemoveReplace(bump.ModulePath)
		for _, h := range subMods {
			if h.RemoveReplace(bump.ModulePath) {
				canRemove = true
			}
		}
		currentVer, err := g.GetCurrentVersion(depDir, bump.ModulePath)
		if err == nil {
			if gitmod.CompareVersions(currentVer, bump.NewVersion) < 0 || canRemove {
				anyChange = true
			}
		} else {
			anyChange = true // can't determine version, assume change needed
		}
	}

	if !anyChange {
		success = true // no mutation happened
		const reason = "already up-to-date"
		g.consoleOutput(fmt.Sprintf("📦 %s → skip (%s) ⏭", depName, reason))
		return CascadeOutcome{Status: CascadeStatusSkipped, Reason: reason}, nil
	}

	// 5. Mutate
	if gomod.Modified {
		if err := gomod.Save(); err != nil {
			return g.reportFail(depName, fmt.Errorf("failed to save go.mod: %w", err))
		}
	}
	for _, h := range subMods {
		if !h.Modified {
			continue
		}
		if err := h.Save(); err != nil {
			return g.reportFail(depName, fmt.Errorf("failed to save %s/go.mod: %w", filepath.Base(h.rootDir), err))
		}
		for _, bump := range bumps {
			if g.HasDependency(filepath.Join(h.rootDir, "go.mod"), bump.ModulePath) {
				if err := pinRequire(h.rootDir, bump.ModulePath, bump.NewVersion); err != nil {
					return g.reportFail(depName, err)
				}
			}
			target := fmt.Sprintf("%s@%s", bump.ModulePath, bump.NewVersion)
			if err := g.runGoGetWithRetry(h.rootDir, target, g.retryAttempts, g.retryDelay); err != nil {
				return g.reportFail(depName, fmt.Errorf("go get in %s failed after retries: %w", filepath.Base(h.rootDir), err))
			}
		}
	}

	for _, bump := range bumps {
		if err := pinRequire(depDir, bump.ModulePath, bump.NewVersion); err != nil {
			return g.reportFail(depName, err)
		}
		target := fmt.Sprintf("%s@%s", bump.ModulePath, bump.NewVersion)
		if err := g.runGoGetWithRetry(depDir, target, g.retryAttempts, g.retryDelay); err != nil {
			return g.reportFail(depName, fmt.Errorf("go get failed after retries: %w", err))
		}
	}

	if output, err := command.RunInDir(depDir, "go", "mod", "tidy"); err != nil {
		return g.reportFail(depName, fmt.Errorf("go mod tidy failed: %s", extractFirstFailure(output)))
	}

	for _, sub := range findSubModuleDirs(depDir) {
		if output, err := command.RunInDir(sub, "go", "mod", "tidy"); err != nil {
			rel := filepath.Base(sub)
			return g.reportFail(depName, fmt.Errorf("go mod tidy failed in %s: %s", rel, extractFirstFailure(output)))
		}
	}

	if localOnly {
		// No gate: nothing is published here; the developer's own gopush gates this tree with the bump in it.
		reason := strings.Join(dirty, ", ") + " has uncommitted changes — commit the bump with that work"
		g.consoleOutput(fmt.Sprintf("📦 %s → %s (%s) ⚠", depName, CascadeStatusLocal, reason))
		success = true
		return CascadeOutcome{Status: CascadeStatusLocal, Reason: reason}, nil
	}

	if hasGoGenerateDirective(depDir) {
		_, _ = command.RunInDir(depDir, "go", "generate", "./...")
	}

	// 6. gotest (gate)
	if output, err := command.RunInDir(depDir, "gotest", "-t", "60", "-skip-race", "-no-badges"); err != nil {
		cause := extractFirstFailure(output)
		line := fmt.Sprintf("📦 %s → %s ❌", depName, cause)
		if p := writeGateLog(depName, output); p != "" {
			line += fmt.Sprintf(" (log: %s)", p)
		}
		g.consoleOutput(line)
		if cause != "" {
			return CascadeOutcome{}, fmt.Errorf("tests failed: %s", cause)
		}
		return CascadeOutcome{}, fmt.Errorf("tests failed: %w", err)
	}

	// 7. Push using pre-resolved action
	// The bump passed its gate and is about to be committed: putting the old files back would undo a commit.
	release()
	depHandler, err := NewGo(git)
	if err != nil {
		return g.reportFail(depName, fmt.Errorf("go handler init failed: %w", err))
	}
	depHandler.SetRootDir(depDir)
	depHandler.cascadeLedger = g.cascadeLedger
	depHandler.consoleOutput = g.consoleOutput
	depHandler.isCascadeDependent = true

	commitMsg := gitmod.BuildDepsCommitMessage(bumps, rootCause)

	if action == gitmod.ActionDepsOnly {
		if output, err := depsOnlyCompiles(depDir, modFiles); err != nil {
			cause := firstCompileError(output)
			line := fmt.Sprintf("📦 %s → %s: %s ❌", depName, msgDepsOnlyNeedsWIP, cause)
			if p := writeGateLog(depName, output); p != "" {
				line += fmt.Sprintf(" (log: %s)", p)
			}
			g.consoleOutput(line)
			return CascadeOutcome{}, fmt.Errorf("%s: %w", msgDepsOnlyNeedsWIP, err)
		}
		committed, err := git.CommitPaths(commitMsg, modFiles...)
		if err != nil {
			return g.reportFail(depName, fmt.Errorf("deps-only commit failed: %w", err))
		}
		if committed {
			if _, err := git.PushWithoutTags(); err != nil {
				return g.reportFail(depName, fmt.Errorf("deps-only push failed: %w", err))
			}
		}
		g.consoleOutput(fmt.Sprintf("📦 %s → %s (%s) ⚠", depName, CascadeStatusDepsOnly, reason))
		success = true
		return CascadeOutcome{Status: CascadeStatusDepsOnly, Reason: reason}, nil
	}

	// Clean tree: full flow (skipTag=false)
	pushRes, err := depHandler.Push(commitMsg, "", true, true, true, true, false, false, "")
	if err != nil {
		g.consoleOutput(fmt.Sprintf("📦 %s → ❌ push failed", depName))
		return CascadeOutcome{}, fmt.Errorf("push failed: %w", err)
	}

	g.consoleOutput(fmt.Sprintf("📦 %s → updated ✅", depName))
	success = true
	return CascadeOutcome{Status: CascadeStatusPublished, Version: pushRes.Tag}, nil
}

// GetCurrentVersion returns the current version of a dependency in a module
func (g *Go) GetCurrentVersion(moduleDir, dependencyPath string) (string, error) {
	// Use go list -m -json dependencyPath directly in moduleDir
	output, err := command.RunInDir(moduleDir, "go", "list", "-m", "-json", dependencyPath)
	if err != nil {
		return "", err
	}

	var mod struct {
		Version string `json:"Version"`
	}
	if err := json.Unmarshal([]byte(output), &mod); err != nil {
		return "", err
	}

	return mod.Version, nil
}

const (
	gateLogPrefix = "gopush-gate-"
	gateLogSuffix = ".log"
)

// writeGateLog saves the full gate output so a failed cascade entry is
// actionable; it returns the path, or "" if the write failed.
func writeGateLog(depName, output string) string {
	fileName := gateLogPrefix + strings.ReplaceAll(depName, "/", "-") + gateLogSuffix
	p := filepath.Join(os.TempDir(), fileName)
	if err := os.WriteFile(p, []byte(output), 0o644); err != nil {
		return ""
	}
	return p
}

// extractFirstFailure returns a short failure label from gotest output
func extractFirstFailure(output string) string {
	var kept []string
	seen := make(map[string]bool)

	for _, line := range strings.Split(output, "\n") {
		if !strings.Contains(line, "❌") {
			continue
		}
		line = strings.TrimPrefix(line, "Tests failed: ")
		for _, seg := range strings.Split(line, ", ") {
			if idx := strings.Index(seg, " ❌"); idx != -1 {
				stage := seg[:idx]
				if !seen[stage] {
					seen[stage] = true
					kept = append(kept, stage)
				}
			}
		}
	}

	if len(kept) == 0 {
		return lastErrorLine(output)
	}
	return strings.Join(kept, ", ")
}

// maxErrorLine keeps a reason readable in one line of the cascade report.
const maxErrorLine = 200

// lastErrorLine is the last line the go command wrote that is not download progress: its reason. "failed" when it
// wrote nothing.
func lastErrorLine(output string) string {
	lines := strings.Split(output, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" || strings.HasPrefix(line, "go: downloading ") || strings.HasPrefix(line, "go: finding ") || strings.HasPrefix(line, "go: found ") {
			continue
		}
		if r := []rune(line); len(r) > maxErrorLine {
			return string(r[:maxErrorLine]) + "…"
		}
		return line
	}
	return CascadeStatusFailed
}

// listCmdDirs returns the names of the subdirectories in cmd/.
// It returns an empty slice (no error) if cmd/ does not exist or is empty.
func (g *Go) listCmdDirs(rootDir string) ([]string, error) {
	cmdDir := filepath.Join(rootDir, "cmd")
	if _, err := os.Stat(cmdDir); os.IsNotExist(err) {
		return nil, nil // No cmd directory, skip silently
	}

	entries, err := os.ReadDir(cmdDir)
	if err != nil {
		return nil, fmt.Errorf("failed to read cmd directory: %w", err)
	}

	var commands []string
	for _, entry := range entries {
		if entry.IsDir() {
			commands = append(commands, entry.Name())
		}
	}

	return commands, nil
}

// Install builds and installs all commands in the cmd/ directory
// It injects the version using ldflags if provided
func (g *Go) Install(version string) error {
	commands, err := g.listCmdDirs(g.rootDir)
	if err != nil {
		return err
	}

	if len(commands) == 0 {
		return nil // No commands found
	}

	ldflags := ""
	actualVersion := version
	if actualVersion == "" && g.git != nil {
		if tag, err := g.git.GetLatestTag(); err == nil && tag != "" {
			actualVersion = tag
		}
	}

	if actualVersion != "" {
		ldflags = fmt.Sprintf("-ldflags=-X main.Version=%s", actualVersion)
	}

	for _, cmd := range commands {
		args := []string{"install"}
		if ldflags != "" {
			args = append(args, ldflags)
		}

		// If the cmd subdir has its own go.mod it is a separate module;
		// install from that directory instead of using ./cmd/<name> from root.
		cmdDir := filepath.Join(g.rootDir, "cmd", cmd)
		installDir := g.rootDir
		pkg := "./cmd/" + cmd
		if _, err := os.Stat(filepath.Join(cmdDir, "go.mod")); err == nil {
			installDir = cmdDir
			pkg = "."
		}

		if err := moveRunningBinaryAside(installDir, pkg); err != nil {
			return fmt.Errorf("failed to install %s: %w", cmd, err)
		}

		args = append(args, pkg)

		if _, err := command.RunInDir(installDir, "go", args...); err != nil {
			return fmt.Errorf("failed to install %s: %w", cmd, err)
		}
	}

	g.consoleOutput(fmt.Sprintf("✅ Installed: %s", strings.Join(commands, ", ")))
	return nil
}

// msgDepsOnlyNeedsWIP: the dependent's last commit with only the new go.mod/go.sum does not compile — the bump
// needs the developer's uncommitted work, so nothing is committed and the developer publishes the whole tree.
const msgDepsOnlyNeedsWIP = "deps only would not compile without the uncommitted changes"

// depsOnlyCompiles checks out HEAD of depDir in a temporary worktree, copies only files (go.mod/go.sum of the
// root and its test submodules) from depDir into it, and runs `go vet ./...` in the root and in every submodule:
// the deps-only commit is exactly that tree, so it must build without the dependent's uncommitted work
// (2026-11-05: mjosefa-cms main got migrate v0.1.0 while the code using it was still uncommitted).
func depsOnlyCompiles(depDir string, files []string) (string, error) {
	top, err := command.RunInDir(depDir, "git", "rev-parse", "--show-toplevel")
	if err != nil {
		return top, err
	}
	rel, err := filepath.Rel(top, depDir)
	if err != nil {
		return "", err
	}
	// The worktree lives in the system temp directory, never beside the repository: the editor watches the workspace,
	// runs `go env GOMOD` in any folder that appears there and reports "getwd: no such file or directory" when it is
	// deleted. Relative replaces that leave the repository are made absolute in the copied go.mod files below.
	wt, err := os.MkdirTemp("", ".gopush-depsonly-"+filepath.Base(top)+"-")
	if err != nil {
		return "", err
	}
	defer os.RemoveAll(wt)
	if out, err := command.RunInDir(depDir, "git", "worktree", "add", "--detach", wt, "HEAD"); err != nil {
		return out, err
	}
	defer command.RunInDir(depDir, "git", "worktree", "remove", "--force", wt)
	wtDep := filepath.Join(wt, rel)
	for _, f := range files {
		b, err := os.ReadFile(filepath.Join(depDir, f))
		if os.IsNotExist(err) {
			continue // a module without dependencies has no go.sum
		}
		if err != nil {
			return "", err
		}
		if err := os.MkdirAll(filepath.Dir(filepath.Join(wtDep, f)), 0o755); err != nil {
			return "", err
		}
		if err := os.WriteFile(filepath.Join(wtDep, f), b, 0o644); err != nil {
			return "", err
		}
	}
	for _, dir := range append([]string{wtDep}, findSubModuleDirs(wtDep)...) {
		relDir, err := filepath.Rel(wt, dir)
		if err != nil {
			return "", err
		}
		if err := rewriteRelativeReplaces(filepath.Join(dir, "go.mod"), filepath.Join(top, relDir), top); err != nil {
			return "", err
		}
		if out, err := command.RunInDir(dir, "go", "vet", "./..."); err != nil {
			return out, err
		}
	}
	return "", nil
}

// firstCompileError is the first line of go vet output that is not a "# package" header.
func firstCompileError(output string) string {
	for _, line := range strings.Split(output, "\n") {
		line = strings.TrimSpace(line)
		if line != "" && !strings.HasPrefix(line, "#") {
			return line
		}
	}
	return "failed"
}

// uncommittedModFiles lists which of files (relative to dir) differ from HEAD or are untracked. git reports
// paths from the repository root, so a file matches by its tail.
func uncommittedModFiles(dir string, files []string) ([]string, error) {
	out, err := command.RunInDir(dir, "git", append([]string{"status", "--porcelain", "--"}, files...)...)
	if err != nil {
		return nil, err
	}
	var dirty []string
	for _, line := range strings.Split(out, "\n") {
		// command.RunInDir trims the output, so the first line may have lost its leading space: split on
		// the first blank rather than cutting at a fixed column.
		fields := strings.SplitN(strings.TrimSpace(line), " ", 2)
		if len(fields) < 2 {
			continue
		}
		path := strings.TrimSpace(fields[1])
		// Paths are relative to the repository root, so dir may add a prefix. The longest file that
		// matches is the one meant: "tests/go.mod" also ends in "/go.mod".
		match := ""
		for _, f := range files {
			f = filepath.ToSlash(f)
			if (path == f || strings.HasSuffix(path, "/"+f)) && len(f) > len(match) {
				match = f
			}
		}
		if match != "" {
			dirty = append(dirty, match)
		}
	}
	return dirty, nil
}

// fileSnapshot is a file's content (or its absence) at one moment, to put back exactly.
type fileSnapshot struct {
	path    string
	data    []byte
	mode    os.FileMode
	existed bool
}

func snapshotFiles(dir string, files []string) ([]fileSnapshot, error) {
	var out []fileSnapshot
	for _, f := range files {
		p := filepath.Join(dir, f)
		info, err := os.Stat(p)
		if os.IsNotExist(err) {
			out = append(out, fileSnapshot{path: p})
			continue
		}
		if err != nil {
			return nil, err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return nil, err
		}
		out = append(out, fileSnapshot{path: p, data: data, mode: info.Mode().Perm(), existed: true})
	}
	return out, nil
}

func (f fileSnapshot) restore() error {
	if !f.existed {
		if err := os.Remove(f.path); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	return os.WriteFile(f.path, f.data, f.mode)
}

var errFoundGoGenerate = errors.New("found go:generate")

// hasGoGenerateDirective reports whether any .go file in the module rooted at dir
// contains a //go:generate directive, skipping hidden/vendor dirs and nested submodules.
func hasGoGenerateDirective(dir string) bool {
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			if path == dir {
				return nil
			}
			name := d.Name()
			if name == "vendor" || name == "node_modules" || strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
				return filepath.SkipDir
			}
			if _, statErr := os.Stat(filepath.Join(path, "go.mod")); statErr == nil {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(d.Name(), ".go") {
			return nil
		}
		data, readErr := os.ReadFile(path)
		if readErr != nil || !bytes.Contains(data, []byte("//go:generate")) {
			return nil
		}
		for _, line := range strings.Split(string(data), "\n") {
			if strings.HasPrefix(line, "//go:generate") {
				return errFoundGoGenerate
			}
		}
		return nil
	})
	return errors.Is(err, errFoundGoGenerate)
}

// releaseTagsRuleLine ensures the published repository's ReleaseTagsRule and returns the line to show: the rule was
// added, or a warning (the code is already published). A private repository of the free plan or an origin outside
// github.com has no rule to keep: "".
func (g *Go) releaseTagsRuleLine() string {
	repo, err := gitmod.OriginRepo(g.rootDir)
	if err != nil {
		return ""
	}
	created, err := (&gitmod.GitHub{}).EnsureReleaseTagsRule(repo)
	switch {
	case errors.Is(err, gitmod.ErrRuleNotEnforceable):
		return ""
	case err != nil:
		return fmt.Sprintf("Warning: %s ruleset not checked: %v", gitmod.ReleaseTagsRule, err)
	case created:
		return "🔒 " + gitmod.ReleaseTagsRule + " (D42)"
	}
	return ""
}
