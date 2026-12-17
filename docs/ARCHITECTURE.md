# Architecture — `webtyp/devflow`

## Overview

`devflow` provides the developer CLIs (`gotest`, `gopush`, `gonew`, `codejob`, `goinstall`) with thin `cmd/*/main.go` entrypoints and all domain logic in the root `devflow` library package.

## Components

- **Publish & replace-chain pipeline** (`go_handler.go`, `go_replaces.go`, `go_replaces_chain.go`, `go_selfdep.go`): validates `go.mod`, pre-flights and publishes unpublished local `replace` dependencies in topological order (`buildUnpublishedReplaceGraph`, `publishReplaceChain`), reconciles `replace`s to pinned versions (`reconcileOwnReplaces`), and publishes root + submodule tags.
- **Consolidated cascade** (`cascade.go`, `cascade_failures.go`): computes multi-root dependent closures (`buildDependentGraphForRoots`, `topologicalSort`) and runs a single consolidated update wave (`runCascadeWave`) across shared external dependents.
- **Test & pentest runner** (`gotest.go`, `gotest_pentest.go`, `gotest_testsindex.go`): runs `go vet`, stdlib/WASM tests, race detection, coverage, style checks, `S-*` pentest gates (`hasPentestTests`, `runPentestTests`, `runGovulncheck`), and `docs/TESTS.md` index validation (`CheckTestsIndex`).
- **CodeJob orchestration** (`codejob.go`, `codejob_state.go`, `codejob_commits.go`, `frontmatter.go`): manages plan frontmatter, branch/session state, and agent loop closure.

## Data Flow

1. `gopush` checks `CodejobPhaseOf` and `go mod verify`.
2. `buildUnpublishedReplaceGraph` traverses `go.mod` and nested submodules (`findSubModuleDirs`) to discover unpublished local `replace` targets and validate against cycles, missing targets, and active sessions.
3. `publishReplaceChain` publishes dependencies leaves-first with compact output and `/tmp/gopush-gate-<name>.log` on failure.
4. Root module reconciles its `go.mod`, runs `gotest`, commits, tags, and triggers `runCascadeWave` once for all published modules in the wave.

## Design Decisions

- **No public API expansion for chain publishing**: `go_replaces_chain.go` keeps all chain-discovery and publishing helpers package-private; `BuildDependentGraph` and `RunCascade` delegate to `buildDependentGraphForRoots` and `runCascadeWave` to avoid parallel cascade paths.
- **Stdlib is idiomatic**: `devflow` is a host CLI/tooling package (not WASM), so stdlib `os`, `path/filepath`, and `strings` are used directly.
