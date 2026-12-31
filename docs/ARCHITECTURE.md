# Architecture — `webtyp/devflow`

## Overview

`devflow` provides the developer CLIs (`gotest`, `gopush`, `gonew`, `codejob`, `goinstall`) with thin `cmd/*/main.go` entrypoints and all domain logic in the root `devflow` library package.

## Components

- **Publish & workspace-wave pipeline** (`go_handler.go`, `go_workspace_wave.go`, `go_replaces.go`, `go_replaces_chain.go`, `go_selfdep.go`): validates `go.mod`, discovers all unpublished workspace repos (`buildWorkspacePublishWave`), executes topological levels in parallel via `GoTestHostSlots()` (`webtyp/device`, `publishWorkspaceWave`), reconciles `replace`s to pinned versions (`reconcileOwnReplaces`), and publishes root + submodule tags.
- **Consolidated cascade** (`cascade.go`, `cascade_failures.go`): computes multi-root dependent closures (`buildDependentGraphForRoots`, `topologicalSort`) and runs a single consolidated update wave (`runCascadeWave`) using a DAG ready-queue scheduler (in-degree based, no level barriers) with a network worker pool (`cascadeNetworkWorkers`) decoupled from `GoTestHostSlots()`. `UpdateDependentModule` skips `go generate ./...` when no `//go:generate` directive exists.
- **Publish queue** (`publish_turn.go`): one publication per user at a time, in order of arrival (`WaitForPublishTurn`); `gopush` and `codejob` take it at their entry point, never inside `Push`, which tests call. See [GOPUSH.md](GOPUSH.md).
- **Test & pentest runner** (`gotest.go`, `gotest_queue.go`, `gotest_pentest.go`, `gotest_testsindex.go`): runs `go vet`, stdlib/WASM tests, race detection, coverage, style checks, `S-*` pentest gates (`hasPentestTests`, `runPentestTests`, `runGovulncheck`), and `docs/TESTS.md` index validation (`CheckTestsIndex`). Host concurrency (`GoTestHostSlots()`) scales dynamically from `webtyp/device` with no fixed cap; E2E `stories` run under their normal `gotest` slot while `devbrowser.AcquireHeadless` governs shared Chrome context concurrency.
- **CodeJob orchestration** (`codejob.go`, `codejob_state.go`, `codejob_commits.go`, `frontmatter.go`): manages plan frontmatter, branch/session state, and agent loop closure.

## Data Flow

1. `gopush` checks `CodejobPhaseOf` and `go mod verify`.
2. `buildUnpublishedReplaceGraph` traverses `go.mod` and nested submodules (`findSubModuleDirs`) to discover unpublished local `replace` targets and validate against cycles, missing targets, and active sessions.
3. By default (`gopush 'msg'`), `publishWorkspaceWave` publishes all unpublished workspace repos in parallel topological levels (`GoTestHostSlots()`) and triggers one consolidated `runCascadeWave` at the end (DAG ready-queue scheduler). With `--no-cascade` or an explicit `[tag]`, `publishReplaceChain` scopes publishing to the current repo and its `replace`s.

## Design Decisions

- **No public API expansion for chain publishing**: `go_replaces_chain.go` keeps all chain-discovery and publishing helpers package-private; `BuildDependentGraph` and `RunCascade` delegate to `buildDependentGraphForRoots` and `runCascadeWave` to avoid parallel cascade paths.
- **Stdlib is idiomatic**: `devflow` is a host CLI/tooling package (not WASM), so stdlib `os`, `path/filepath`, and `strings` are used directly.
