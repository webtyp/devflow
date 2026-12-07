---
PLAN: "fix(gopush): local replaces in nested modules (tests/go.mod, stories/go.mod) are reconciled like the root go.mod"
EXECUTOR: antigravity
REVIEWER: none
---

> Read AGENTS.md at the repo root before any change.
> **Finish by yourself:** when the delivery check passes, you are done. Never ask whether to proceed.

# gopush leaves local replaces in nested `go.mod` files

## The defect (seen 2026-12-07)

`webtyp/rpc`, `webtyp/auth` and `webtyp/dbsync` were tagged with `tests/go.mod` still containing
`replace webtyp.com/router => ../../router` and `replace webtyp.com/crud => ../../crud`. Those tags build only on
this machine. gopush reads replaces only from the **root** `go.mod`, in three places:

| Site | What it does today | Hole |
|---|---|---|
| `reconcileOwnReplaces` (`go_replaces.go`) | before a tag, pins every replaced module that is published, refuses the tag if one is not | reads only `<root>/go.mod` |
| `UpdateDependentModule` step 4 (`go_handler.go`) | the cascade drops the dependent's replace of the module just published | calls `RemoveReplace` only on the root `go.mod` |
| `GoModHandler.ObjectsToPublish` (`go_mod.go`) | a dependent with a replace of another module goes deps-only (no tag) | `HasOtherReplaces` looks only at the root `go.mod` |

A nested module is every direct subfolder with its own `go.mod`: `findSubModuleDirs(root)` in `gotest.go` (already
used by the cascade to snapshot and tidy them). A replace that points **inside the repo** (`tests/go.mod`:
`replace webtyp.com/rpc => ..`) is the repo's own module and always stays, as `TestOwnReplaces_SelfReferenceIsKept`
already rules for the root.

## Tools

```bash
go install webtyp.com/devflow/cmd/gotest@latest
export PATH="$PATH:$(go env GOPATH)/bin"
```

## Design gate

1. **Prior art:** Go workspaces (`go.work`, https://go.dev/ref/mod#workspaces) keep local overrides out of `go.mod`
   entirely; `goreleaser` refuses a dirty tree; `gorelease` (golang.org/x/exp/cmd/gorelease) reports a `replace` as
   incompatible with publishing. All agree a published `go.mod` carries no local path. gopush already applies that
   to the root; this extends it to every module of the repo.
2. **Names:** no exported symbol changes. Messages name the file: `github.com/x/lib in tests/go.mod (uncommitted work)`.
3. **Ledger:** concepts +0, files the developer touches −1 (no hand clean-up of `tests/go.mod`), ways to do it +0.
4. **Where:** `devflow`, the only owner of gopush.
5. **Deletes:** the manual step «remove the replace from tests/go.mod by hand».

## Stage 1 — red tests (commit them first)

Two test files, verified red against the current code and green after Stage 2.

1. Append to `tests/own_replaces_test.go` (reuses `ownReplacesWorkspace`, `goCommandsMocked`, `testChdir`,
   `newGoHandlerWithMockBackup` already in the package):

```go
// withTestModule gives app a tests/ module (as webtyp repos keep heavy test dependencies apart, skill
// isomorphic-libraries) that replaces its parent with "=> .." and lib with a local path. It returns the tests dir.
func withTestModule(t *testing.T, app string) string {
	t.Helper()
	tests := filepath.Join(app, "tests")
	os.MkdirAll(tests, 0o755)
	os.WriteFile(filepath.Join(tests, "go.mod"), []byte("module github.com/test/app/tests\n\ngo 1.20\n\n"+
		"require (\n\tgithub.com/test/app v0.0.0-00010101000000-000000000000\n\tgithub.com/test/lib v0.0.0-00010101000000-000000000000\n)\n\n"+
		"replace github.com/test/app => ..\n\nreplace github.com/test/lib => ../../lib\n"), 0o644)
	os.WriteFile(filepath.Join(tests, "x_test.go"), []byte("package tests\n"), 0o644)
	return tests
}

func TestOwnReplaces_TestModuleReplaceIsPinned(t *testing.T) {
	app, _ := ownReplacesWorkspace(t)
	tests := withTestModule(t, app)
	goCommandsMocked(t)
	defer testChdir(t, app)()
	g := newGoHandlerWithMockBackup(t, &MockGitClient{latestTag: "v0.0.0"})

	if _, err := g.Push("fix", "v0.0.1", true, true, true, true, false, false, ""); err != nil {
		t.Fatalf("Push: %v", err)
	}
	mod, _ := os.ReadFile(filepath.Join(tests, "go.mod"))
	if strings.Contains(string(mod), "replace github.com/test/lib") {
		t.Errorf("tests/go.mod must not keep the replace of a published module:\n%s", mod)
	}
	if !strings.Contains(string(mod), "github.com/test/lib v1.2.3") {
		t.Errorf("tests/go.mod must require lib at its published tag v1.2.3:\n%s", mod)
	}
	if !strings.Contains(string(mod), "replace github.com/test/app => ..") {
		t.Errorf("the replace of the repo's own module must stay:\n%s", mod)
	}
}

func TestOwnReplaces_TestModuleUnpublishedRefusesToTag(t *testing.T) {
	app, lib := ownReplacesWorkspace(t)
	tests := withTestModule(t, app)
	// only tests/go.mod replaces lib: the root requires it at a real tag
	os.WriteFile(filepath.Join(app, "go.mod"), []byte("module github.com/test/app\n\ngo 1.20\n"), 0o644)
	os.WriteFile(filepath.Join(lib, "wip.go"), []byte("package lib\n"), 0o644)
	goCommandsMocked(t)
	defer testChdir(t, app)()
	g := newGoHandlerWithMockBackup(t, &MockGitClient{latestTag: "v0.0.0"})

	_, err := g.Push("feat", "v0.0.1", true, true, true, true, false, false, "")
	if err == nil || !strings.Contains(err.Error(), "github.com/test/lib") || !strings.Contains(err.Error(), "tests/go.mod") {
		t.Fatalf("a replace in tests/go.mod of a module with unpublished work must refuse to tag, naming the module and the file; got %v", err)
	}
	mod, _ := os.ReadFile(filepath.Join(tests, "go.mod"))
	if !strings.Contains(string(mod), "replace github.com/test/lib => ../../lib") {
		t.Error("a refused publish must leave tests/go.mod untouched")
	}
}
```

2. New file `tests/nested_replaces_test.go`:

```go
package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

// A repo keeps heavy test dependencies in tests/go.mod (skill isomorphic-libraries). A local replace written there
// while a change spans repos must be dropped by the cascade exactly like the one in the root go.mod, or the next
// publish carries it (2026-12-07: rpc, auth and dbsync tagged a tests/go.mod with replaces of router and crud).

// nestedReplacesDependent builds a dependent repo whose root requires mylib and whose tests/go.mod replaces both its
// own module (=> .., legitimate) and mylib (=> ../../mylib, a cross-repo local replace). extraTestsReplace is
// appended to tests/go.mod. The tree has uncommitted work (notes.txt), so the cascade commits deps-only and creates
// no tag: the test is about go.mod, not tagging. It returns the dependent dir and a pointer to the go commands run, each as "dir: args".
func nestedReplacesDependent(t *testing.T, extraTestsReplace string) (depDir string, goCalls *[]string) {
	t.Helper()
	tmp := t.TempDir()
	depDir = filepath.Join(tmp, "myapp")
	tests := filepath.Join(depDir, "tests")
	os.MkdirAll(tests, 0o755)
	os.WriteFile(filepath.Join(depDir, "go.mod"), []byte("module github.com/test/myapp\n\ngo 1.20\n\nrequire github.com/test/mylib v0.0.0\n"), 0o644)
	os.WriteFile(filepath.Join(tests, "go.mod"), []byte("module github.com/test/myapp/tests\n\ngo 1.20\n\n"+
		"require (\n\tgithub.com/test/myapp v0.0.0\n\tgithub.com/test/mylib v0.0.0\n)\n\n"+
		"replace github.com/test/myapp => ..\n\nreplace github.com/test/mylib => ../../mylib\n"+extraTestsReplace), 0o644)

	var mu sync.Mutex
	calls := []string{}
	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })
	command.Exec = func(name string, args ...string) *exec.Cmd {
		joined := strings.Join(args, " ")
		switch name {
		case "git":
			switch {
			case joined == "rev-parse --show-toplevel":
				return exec.Command("echo", depDir)
			case strings.HasPrefix(joined, "status --porcelain"):
				return exec.Command("echo", " M notes.txt")
			case strings.HasPrefix(joined, "diff"):
				return exec.Command("false")
			}
			return exec.Command("true")
		case "go":
			if joined == "version" {
				return exec.Command("echo", "go version go1.20 linux/amd64")
			}
			if strings.HasPrefix(joined, "list -m -f") {
				return exec.Command("echo", "v0.0.0") // GetCurrentVersion
			}
			cmd := exec.Command("true")
			mu.Lock()
			calls = append(calls, "go "+joined)
			mu.Unlock()
			return cmd
		case "gotest":
			return exec.Command("echo", "tests ok")
		}
		return orig(name, args...)
	}
	return depDir, &calls
}

func TestNestedReplaces_CascadeDropsReplaceInTestModule(t *testing.T) {
	depDir, _ := nestedReplacesDependent(t, "")
	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetConsoleOutput(func(string) {})
	g.SetRetryConfig(time.Millisecond, 1)

	if _, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/mylib", NewVersion: "v0.0.1"}}, "feat: test"); err != nil {
		t.Fatalf("UpdateDependentModule: %v", err)
	}
	mod, _ := os.ReadFile(filepath.Join(depDir, "tests", "go.mod"))
	if strings.Contains(string(mod), "replace github.com/test/mylib") {
		t.Errorf("the cascade must drop the replace of the published module from tests/go.mod:\n%s", mod)
	}
	if !strings.Contains(string(mod), "replace github.com/test/myapp => ..") {
		t.Errorf("the replace of the dependent's own module must stay:\n%s", mod)
	}
}

func TestNestedReplaces_OtherReplaceInTestModuleGoesDepsOnly(t *testing.T) {
	depDir, _ := nestedReplacesDependent(t, "\nreplace github.com/test/other => ../../other\n")
	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetConsoleOutput(func(string) {})
	g.SetRetryConfig(time.Millisecond, 1)

	outcome, err := g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/mylib", NewVersion: "v0.0.1"}}, "feat: test")
	if err != nil {
		t.Fatalf("UpdateDependentModule: %v", err)
	}
	if outcome.Status != devflow.CascadeStatusDepsOnly || !strings.Contains(outcome.Reason, gitmod.ObjectionOtherReplaces) {
		t.Errorf("a replace of another module in tests/go.mod must make the dependent deps-only (%s), got %+v", gitmod.ObjectionOtherReplaces, outcome)
	}
	mod, _ := os.ReadFile(filepath.Join(depDir, "tests", "go.mod"))
	if !strings.Contains(string(mod), "replace github.com/test/other => ../../other") {
		t.Errorf("a replace of a module that was not published stays until that module is:\n%s", mod)
	}
}
```

Run `go test ./tests -run 'TestNestedReplaces|TestOwnReplaces_TestModule'`: all four must FAIL now.

## Stage 2 — the fix (three sites)

Apply exactly this diff (verified: the four tests pass and the full `gotest` is green). `go_mod.go` gains the
import `"slices"`.

```diff
--- go_handler.go
+++ go_handler.go
@@ -620,9 +620,22 @@
 	}()
 
 	// 4. Check if already up-to-date AND no replace to remove
+	// A nested module (tests/go.mod, stories/go.mod) may carry the same local replace as the root: it is dropped
+	// with it, and that module is moved to the new version too.
+	var subMods []*GoModHandler
+	for _, sub := range findSubModuleDirs(depDir) {
+		h := NewGoModHandler()
+		h.SetRootDir(sub)
+		subMods = append(subMods, h)
+	}
 	anyChange := false
 	for _, bump := range bumps {
 		canRemove := gomod.RemoveReplace(bump.ModulePath)
+		for _, h := range subMods {
+			if h.RemoveReplace(bump.ModulePath) {
+				canRemove = true
+			}
+		}
 		currentVer, err := g.GetCurrentVersion(depDir, bump.ModulePath)
 		if err == nil {
 			if gitmod.CompareVersions(currentVer, bump.NewVersion) < 0 || canRemove {
@@ -646,6 +659,20 @@
 			return g.reportFail(depName, fmt.Errorf("failed to save go.mod: %w", err))
 		}
 	}
+	for _, h := range subMods {
+		if !h.Modified {
+			continue
+		}
+		if err := h.Save(); err != nil {
+			return g.reportFail(depName, fmt.Errorf("failed to save %s/go.mod: %w", filepath.Base(h.rootDir), err))
+		}
+		for _, bump := range bumps {
+			target := fmt.Sprintf("%s@%s", bump.ModulePath, bump.NewVersion)
+			if _, err := command.RunWithRetry(h.rootDir, "go", []string{"get", target}, g.retryAttempts, g.retryDelay); err != nil {
+				return g.reportFail(depName, fmt.Errorf("go get in %s failed after retries: %w", filepath.Base(h.rootDir), err))
+			}
+		}
+	}
 
 	for _, bump := range bumps {
 		target := fmt.Sprintf("%s@%s", bump.ModulePath, bump.NewVersion)
--- go_mod.go
+++ go_mod.go
@@ -6,6 +6,7 @@
 	"os"
 	"os/exec"
 	"path/filepath"
+	"slices"
 	"strings"
 	"sync"
 	"time"
@@ -372,6 +373,21 @@
 	if m.HasOtherReplaces(ctx.ModulePaths...) {
 		return gitmod.ActionDepsOnly, gitmod.ObjectionOtherReplaces
 	}
+	root, _ := filepath.Abs(ctx.RepoDir)
+	for _, sub := range findSubModuleDirs(ctx.RepoDir) {
+		h := NewGoModHandler()
+		h.SetRootDir(sub)
+		entries, _ := h.GetReplacePaths()
+		for _, e := range entries {
+			if e.LocalPath == root || strings.HasPrefix(e.LocalPath, root+string(filepath.Separator)) {
+				continue // tests/go.mod: "=> .." is the repo's own module
+			}
+			if slices.Contains(ctx.ModulePaths, e.ModulePath) {
+				continue // the module being bumped: its replace is dropped by the cascade
+			}
+			return gitmod.ActionDepsOnly, gitmod.ObjectionOtherReplaces
+		}
+	}
 	return gitmod.ActionNone, ""
 }
 
--- go_replaces.go
+++ go_replaces.go
@@ -25,30 +25,33 @@
 //   - it is not published: the publish is refused naming it, unless KeepReplaces says to go ahead;
 //   - a replace to this module's own directory ("=> ./", a subpackage's go.mod) is not another module's: it stays.
 func (g *Go) reconcileOwnReplaces() error {
-	gomod := &GoModHandler{}
-	gomod.SetRootDir(g.rootDir)
-	entries, err := gomod.GetReplacePaths()
-	if err != nil {
-		return fmt.Errorf("go.mod replaces could not be read: %w", err)
-	}
 	root, err := filepath.Abs(g.rootDir)
 	if err != nil {
 		return err
 	}
 
-	type pin struct{ module, tag string }
+	type pin struct{ dir, file, module, tag string }
 	var pins []pin
 	var unpublished []string
-	for _, e := range entries {
-		if e.LocalPath == root || strings.HasPrefix(e.LocalPath, root+string(filepath.Separator)) {
-			continue
+	for _, dir := range append([]string{root}, findSubModuleDirs(root)...) {
+		file, _ := filepath.Rel(root, filepath.Join(dir, "go.mod"))
+		gomod := &GoModHandler{}
+		gomod.SetRootDir(dir)
+		entries, err := gomod.GetReplacePaths()
+		if err != nil {
+			return fmt.Errorf("%s replaces could not be read: %w", file, err)
 		}
-		tag, why := publishedTag(e.LocalPath)
-		if why != "" {
-			unpublished = append(unpublished, e.ModulePath+" ("+why+")")
-			continue
+		for _, e := range entries {
+			if e.LocalPath == root || strings.HasPrefix(e.LocalPath, root+string(filepath.Separator)) {
+				continue // the repo's own module (tests/go.mod: "=> ..") is not another module
+			}
+			tag, why := publishedTag(e.LocalPath)
+			if why != "" {
+				unpublished = append(unpublished, e.ModulePath+" in "+file+" ("+why+")")
+				continue
+			}
+			pins = append(pins, pin{dir, file, e.ModulePath, tag})
 		}
-		pins = append(pins, pin{e.ModulePath, tag})
 	}
 
 	if len(unpublished) > 0 && !g.keepReplaces {
@@ -56,19 +59,24 @@
 			strings.Join(unpublished, ", "))
 	}
 
+	tidy := map[string]bool{}
 	for _, p := range pins {
-		if _, err := command.RunInDir(g.rootDir, "go", "mod", "edit", "-dropreplace="+p.module, "-require="+p.module+"@"+p.tag); err != nil {
-			return fmt.Errorf("go.mod could not pin %s at %s: %w", p.module, p.tag, err)
+		if _, err := command.RunInDir(p.dir, "go", "mod", "edit", "-dropreplace="+p.module, "-require="+p.module+"@"+p.tag); err != nil {
+			return fmt.Errorf("%s could not pin %s at %s: %w", p.file, p.module, p.tag, err)
 		}
-		g.log("go.mod:", p.module, "required at", p.tag, "(local replace dropped)")
+		g.log(p.file+":", p.module, "required at", p.tag, "(local replace dropped)")
+		tidy[p.dir] = true
 	}
-	if len(pins) > 0 {
+	for _, dir := range append([]string{root}, findSubModuleDirs(root)...) {
+		if !tidy[dir] {
+			continue
+		}
 		// GOPROXY=direct: a tag created minutes ago is not in the module proxy yet.
 		cmd := command.Exec("go", "mod", "tidy")
-		cmd.Dir = g.rootDir
+		cmd.Dir = dir
 		cmd.Env = append(os.Environ(), "GOPROXY=direct", "GOFLAGS=-mod=mod")
 		if out, err := cmd.CombinedOutput(); err != nil {
-			return fmt.Errorf("go mod tidy failed after pinning replaced modules: %w\n%s", err, out)
+			return fmt.Errorf("go mod tidy failed in %s after pinning replaced modules: %w\n%s", dir, err, out)
 		}
 	}
 	return nil
```

## Stage 3 — docs

- `docs/GOPUSH.md` line 17 (`--keep-replaces`): «reconciles this module's own `go.mod`» → «reconciles this module's
  own `go.mod` and every nested module's (`tests/go.mod`, `stories/go.mod`); a replace pointing inside the repo
  (`=> ..`) is the repo's own module and stays».
- `docs/GOPUSH.md` line 37 (Guard check): after «If it has local `replace`s for OTHER modules» add «(in the root
  `go.mod` or in a nested one)»; line 39: «Removes replace directive for published module» → «Removes the replace of
  the published module from the root `go.mod` and every nested `go.mod`, and `go get`s it there».
- If `docs/TESTS.md` exists, add one row per new test (format of the **testing** skill).
- Skill `~/Dev/Project/webtyp/devskills/skills/codejob/SKILL.md`, bullet «The module being published carries no local
  replaces either»: after «Before it creates a tag, `gopush` reconciles its own `go.mod`» add «and every nested
  `go.mod` (`tests/`, `stories/`)». Then run the skill sync described in the **devskills** skill.

## Delivery check

- `gotest` in `webtyp/devflow` green (a failure or a test that could not run = failed delivery).
- `grep -n "findSubModuleDirs" go_replaces.go go_mod.go go_handler.go` → one hit in each file at least.
- `goinstall` (installs the new `gopush`), then in `webtyp/rpc`: `grep -n '=> \.\./\.\.' tests/go.mod` → empty.

## Out of scope (note for the owner)

A nested module can keep an old *indirect* version that no longer compiles with a newer dependency (2026-12-07:
`clinical_encounter/stories` and `service_catalog/stories` held `devbrowser` v0.6.32 after `mcp` removed `Tool.Args`).
The same day `appointment_booking`, `business_calendar`, `room_layout` and `staff_manager` had `stories/go.mod` with `mcp` v0.3.37 and `crud` v0.0.27, which no longer compile with `router` v0.5.18, and 7 nested `go.mod` (`layout/tests`, `svg/tests`, 5 `stories`) carried replaces committed long ago (cleaned by hand). That is a different hole: the cascade does not reach a nested module that holds the dependency only as `// indirect`. It gets its own plan.

## Stages

| # | Files | Done when |
|---|---|---|
| 1 | `tests/own_replaces_test.go`, `tests/nested_replaces_test.go` | the 4 tests fail |
| 2 | `go_replaces.go`, `go_handler.go`, `go_mod.go` | the 4 tests pass, `gotest` green |
| 3 | `docs/GOPUSH.md`, `docs/TESTS.md` (if present), devskills `codejob` | text as above |
