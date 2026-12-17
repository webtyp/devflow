# gopush Flow

Universal build+publish pipeline. Detects `go.mod` to choose between plain git
push or the full Go workflow. Dependents are updated through a **transitive
cascade coordinator** (topological order, one commit+tag per module per wave).

> **Target flow.** The executable contract lives in the test suite — each
> diagram section links the tests that lock it. Implementation must make those
> tests pass without changing their expectations.

## Contract → tests

| Contract | Locked by |
|---|---|
| Dirty-guard per node: pathspec-limited commit (`go.mod`+`go.sum` only), no tag, never `git add .`/`-A` | [`TestUpdateDependentModule_DirtyTreeCommitsOnlyGoModAndSum`](../../tests/dependents_guard_test.go) |
| Git primitives: `StatusPorcelain`, `CommitPaths`, `DiffShortStat` (diff vs HEAD, staged or not), `WorkTreeDirtyBeyond` | [`tests/dependents_guard_test.go`](../../tests/dependents_guard_test.go) |
| Graph: transitive closure, topological order, single node per module, cycle = error, `MaxCascadeDepth = 10` | [`TestBuildDependentGraph_*`](../../tests/cascade_test.go) |
| Wave semantics: one call per node with ALL published bumps, failure cuts only its branch, partial updates allowed, deps-only does not propagate, skipped when zero bumps | [`TestRunCascade_*`](../../tests/cascade_test.go) |
| Cascade failures recorded: failed nodes recorded to ledger, shown until upgraded, cleared on success/up-to-date | [`TestCascadeFailures_*`](../../tests/cascade_failures_test.go) |
| Publish-objector chain: existing managers (`GoModHandler`/`Git`/`CodeJob`) implement `ObjectsToPublish`; strongest action wins (`Skip > DepsOnly > None`); `PLAN.md` pending → deps-only | [`tests/publish_objector_test.go`](../../tests/publish_objector_test.go) |
| Deps commit format: `deps:` title, `cause:` line propagating the root message, bump list | [`TestBuildDepsCommitMessage`](../../tests/commit_message_test.go) |
| Root push: user title intact + `--shortstat` body | [`TestGoPush_AppendsShortStatBody`](../../tests/go_handler_test.go) |
| `UpdateDependentModule` carries `rootCause` (4th parameter) | [`TestUpdateDependentModule`](../../tests/go_handler_test.go) |
| Active session protection: `UpdateDependentModule` does NOT touch the repo at all | [`TestUpdateDependentModule_ActiveSessionLeavesRepoUntouched`](../../tests/dependents_guard_test.go) |
| Other replaces (unrelated modules) go deps-only: bump lands, no tag, no propagation | [`TestUpdateDependentModule_OtherReplacesGoesDepsOnly`](../../tests/dependents_guard_test.go) |
| Up-to-date protection: `UpdateDependentModule` does NOT touch the repo at all | [`TestUpdateDependentModule_UpToDateLeavesRepoUntouched`](../../tests/dependents_guard_test.go) |
| `RunCascade` blinda el tag rancio: un nodo saltado o deps-only no propaga nada | [`TestRunCascade_SkippedNodeDoesNotPropagate`](../../tests/cascade_test.go) |
| `Go.Push` bloqueado por sesión `CODEJOB` activa | [`TestGoPush_BlockedOnRunningPhase`](../../tests/go_handler_test.go) |
| Node result is a typed `CascadeOutcome`; status is never inferred from substrings | (Contractual type safety) |
| Local `replace` chain (linear and diamond): discovers unpublished deps transitively (root and `tests/go.mod` submodules), sorts leaves → root, publishes each with its own auto-tag, waits for availability, and pins the tag in consumer | [`TestReplaceChain_LinearOrder`](../../tests/replace_chain_test.go), [`TestReplaceChain_DiamondOrder`](../../tests/replace_chain_test.go), [`TestReplaceChain_SubmoduleReplacePublishedFirst`](../../tests/replace_chain_test.go) |
| Pre-flight before publishing anything: `replace` cycle, missing target/`go.mod`, or dependency with active `PhaseRunning` session aborts without publishing any repo | [`TestReplaceChain_CycleAbortsBeforePublishing`](../../tests/replace_chain_test.go), [`TestReplaceChain_MissingTargetAbortsBeforePublishing`](../../tests/replace_chain_test.go), [`TestReplaceChain_ActiveSessionAbortsBeforePublishing`](../../tests/replace_chain_test.go) |
| Explicit tag and message: message reused on deps with changes; explicit tag applies only to root; clean dep with unpushed local tag only pushes the tag | [`TestReplaceChain_ExplicitTagAppliesOnlyToRoot`](../../tests/replace_chain_test.go), [`TestReplaceChain_UnpushedLocalTagPushesWithoutNewCommit`](../../tests/replace_chain_test.go) |
| Mid-chain failure and compact output: if a dep fails tests, stops chain, saves log to `/tmp/gopush-gate-<name>.log`, and reports published, failed, and pending; on success emits one compact line per repo | [`TestReplaceChain_MidChainFailureStopsAndReports`](../../tests/replace_chain_test.go) |
| Consolidated cascade: all published modules in the chain trigger a single cascade at the end; a shared external dependent receives all bumps together in one call | [`TestReplaceChain_ConsolidatedCascadeSinglePass`](../../tests/replace_chain_test.go) |
| Workspace wave by default (`gopush 'msg'` without `--no-cascade` or explicit tag): discovers all unpublished repos in workspace, skips active `codejob` sessions, builds global DAG by levels (`topologicalLevels`), runs each level in parallel via `GoTestHostSlots()` (`webtyp/device`), cuts only affected branch on failure, and triggers a single consolidated `runCascadeWave` at the end | [`tests/workspace_wave_test.go`](../../tests/workspace_wave_test.go) |
| Fast cascade gate: `gotest -t 60 -skip-race -no-badges` (with Go cache active) | [`TestCascadeGate_UsesFastGotestFlags`](../../tests/workspace_wave_test.go) |
| `WaitForVersionAvailable` and `go get` use `GOPROXY=direct`, and `verifiedVersions` avoids re-verifying the same `module@tag` within a wave | [`TestWaitForVersionAvailable_UsesDirectProxyAndCachesPerWave`](../../tests/workspace_wave_test.go) |

## Main pipeline

```mermaid
flowchart TD
    A[gopush 'msg' tag] --> AC{CODEJOB phase == running?}
    AC -- Yes --> ACE[Exit 1: gopush blocked<br/>repo under agent control]
    AC -- No --> B{go.mod exists?}
    B -- No --> C[git add + commit + push<br/>tag if !skipTag]
    B -- No --> C[git add + commit + push<br/>tag if !skipTag]
    C --> M[Backup]
    M --> D[Done: print summary]
    B -- Yes --> V{skipVerify?}
    V -- No --> VR[go mod verify]
    VR --> VF{Verify pass?}
    VF -- No --> VE[Exit 1: actionable error<br/>unknown revision / checksum / go.sum]
    VF -- Yes --> RC{skipTag or keepReplaces?}
    V -- Yes --> RC
    RC -- Yes --> RR[reconcileOwnReplaces]
    RC -- No --> RG[buildUnpublishedReplaceGraph<br/>pre-flight: cycles, paths, active session]
    RG -- Error --> RGE[Exit 1: abort before publishing]
    RG -- Has deps --> RGP["Print 📋 Publish order: ...<br/>publish deps leaves → root (compact output + WaitForVersionAvailable)"]
    RGP -- Fail --> RGF[Exit 1: log /tmp/gopush-gate-&lt;name&gt;.log<br/>report published, failed, pending]
    RGP -- Pass --> RR
    RG -- No deps --> RR
    RR --> E[Run gotest]
    E --> F{Tests pass?}
    F -- No --> G[Exit 1]
    F -- Yes --> H[git add + commit + push<br/>title = user msg, body = diff --shortstat<br/>tag if !skipTag]
    H --> I{cmd/ exists?}
    I -- Yes --> J[Install binaries<br/>print each ✅ to console]
    I -- No --> K{skipDependents or --no-cascade?}
    J --> K
    K -- Yes --> M
    K -- No --> W[buildDependentGraphForRoots<br/>transitive closure + topological sort]
    W --> WC{Cycle or levels > MaxCascadeDepth?}
    WC -- Yes --> WE[Error: abort cascade<br/>nothing published from it]
    WE --> M
    WC -- No --> L0[runCascadeWave: consolidated single pass<br/>for root + chainPublished + submodules]
    L0 --> RPT[Print CascadeReport table]
    RPT --> M
```

- Shortstat body: computed **before** staging, so its contract is
  `git diff HEAD --shortstat` (staged or not) — a `--cached`-only
  implementation returns empty at message-build time
  ([`TestGitDiffShortStat`](../../tests/dependents_guard_test.go)).
- Graph rules: cycles abort with an explicit error before anything is
  published; `MaxCascadeDepth = 10` topological levels
  ([`TestBuildDependentGraph_CycleIsAnError`, `TestBuildDependentGraph_DepthLimit`](../../tests/cascade_test.go)).
- Workspace wave by default (`gopush 'msg'` without `--no-cascade` or explicit tag): discovers all unpublished repos in the workspace, skips active `codejob` sessions, builds the global DAG by levels (`topologicalLevels`), executes each level in parallel via `GoTestHostSlots()` (`webtyp/device`), cuts only the affected branch on failure, and triggers a single consolidated `runCascadeWave` at the end.
- Fast cascade gate: `gotest -t 60 -skip-race -no-badges` (with Go cache active).
- `WaitForVersionAvailable` and `go get` use `GOPROXY=direct`, and `verifiedVersions` avoids re-verifying the same `module@tag` within a wave.

## Per-node cascade processing

Each dependent node is processed **exactly once** per wave
([`TestRunCascade_DiamondProcessesNodeOnceWithAllBumps`](../../tests/cascade_test.go)),
receiving the bumps of ALL its in-cascade dependencies published in this wave.
A node with zero available bumps (every upstream failed or published nothing)
is **skipped**; a node with some failed upstreams is still processed with the
bumps that did publish — partial updates are safe: the module simply stays on
the old version of the failed dependency
([`TestRunCascade_FailureCutsOnlyItsBranch`](../../tests/cascade_test.go)).

Whether a node publishes is decided by a **publish-objector chain**: the go
publisher asks each domain manager "do you object to publishing this repo?" and
takes the strongest action (`Skip > DepsOnly > None`). No manager owns another's
concern — each existing manager implements `ObjectsToPublish` for its own domain
([`TestResolvePublishAction_*`](../../tests/publish_objector_test.go)):

| Objector (existing manager) | Objects when | Action |
|---|---|---|
| `GoModHandler` | `go.mod` has local `replace`s for modules NOT in this wave's bumps | `DepsOnly` |
| `CodeJob` | active session (phase running or review) | `Skip` |
| `CodeJob` | a `docs/PLAN.md` is pending in the repo | `DepsOnly` |
| `Git` | worktree dirty beyond `go.mod`/`go.sum` (`.env`/`.gitignore` ignored) | `DepsOnly` |

```mermaid
flowchart TD
    N[Node: dependent module<br/>+ bumps from published upstreams] --> NR[resolvePublishAction:<br/>ask GoModHandler / Git / CodeJob objectors<br/>strongest wins Skip &gt; DepsOnly &gt; None]
    NR --> N1{action == Skip?<br/>codejob session active}
    N1 -- Yes --> NS1[⏭ repo untouched<br/>nothing mutated, no tests, no propagation]
    N1 -- No --> N3{already up-to-date?}
    N3 -- Yes --> NS1
    N3 -- No --> N2[Remove replace of published deps<br/>go get all bumps + go mod tidy + go generate]
    N2 --> N4[Run gotest]
    N4 -- fail --> NF[❌ revert go.mod/go.sum<br/>report: failed — branch cut]
    N4 -- pass --> N5{action == DepsOnly?<br/>dirty tree / PLAN.md pending / other replaces}
    N5 -- Yes --> N6[CommitPaths: ONLY go.mod+go.sum<br/>deps msg + cause, push WITHOUT tag<br/>report: deps-only ⚠ — no propagation]
    N5 -- No --> N7[action == None: commit deps msg + cause<br/>tag + push with tags<br/>report: published ✅]
    N7 --> N8[Published version feeds<br/>next topological level]
```

Guard rails:

- **`git add .` (or `-A`, or any path beyond `go.mod`/`go.sum`) never runs on a
  dependent** — a `DepsOnly` node (dirty tree, e.g. WIP like `webtyp/sse`, or a
  pending `docs/PLAN.md`) only ever gets a pathspec-limited
  `git add go.mod go.sum`. Developer WIP is never swept into a deps commit
  ([`TestUpdateDependentModule_DirtyTreeCommitsOnlyGoModAndSum`](../../tests/dependents_guard_test.go)).
- The dirty objector (`Git`) uses `WorkTreeDirtyBeyond` — `.env` and `.gitignore`
  are always ignored, same rule as `HasPendingChanges`
  ([`TestWorkTreeDirtyBeyond`](../../tests/dependents_guard_test.go)).
- **`Skip` nodes (active `CODEJOB` session): the repo is NOT
  touched at all** — no `go.mod` write, no `go get`, no tests. Nothing propagates
  downstream.
- **A skipped or deps-only node never contributes a version** to the next
  topological level (it used to leak its stale tag as if freshly published).
- `DepsOnly` nodes run tests as a gate, then commit only `go.mod`/`go.sum` without
  a tag; nothing propagates (no new version). A repo with a pending `docs/PLAN.md`
  absorbs the bump but is not published, since incoming agent work will change it.
  A repo with a local `replace` for a module OTHER than the ones just published
  (e.g. actively developing two sibling libraries locally at once) also lands here:
  the specific bump it was waiting for is applied and tested, but the release is
  withheld because the repo still depends on unpublished local code elsewhere —
  the unrelated `replace` itself is left untouched.
- **Commit message** is deterministic, built by `BuildDepsCommitMessage`
  ([`TestBuildDepsCommitMessage`](../../tests/commit_message_test.go)):
  ```
  deps: update router to v0.1.3

  cause: feat: rutas con parámetros opcionales   ← root gopush message, propagated

  - webtyp.com/router v0.1.2 → v0.1.3
  ```

## Output behavior

### Replace chain output (compact)

```text
📋 Publish order: dom → layout → app
📦 dom → v0.1.1 ✅
📦 layout → v0.1.1 ✅
```

### Real-time console output (streaming, as each completes)

**Install** prints a single summary line:
```
✅ Installed: gotest, gopush, codejob
```

**Cascade nodes** print one line per node (result only):
```
📦 mylib → published v0.3.1 ✅
📦 sse → deps only (dirty tree) ⚠
📦 otherlib → tests failed ❌
📦 leaflib → skipped (no published upstreams) ⏭
📦 ssr/tests → updated ✅
```

### Cascade report (end of cascade)

```
📦 Cascade report
  mylib    → published v0.3.1 ✅
  sse      → deps only (dirty tree) ⚠
  otherlib → failed: tests ❌
  leaflib  → skipped (upstream failed) ⏭
```

### Final summary (single line, main package only)

The summary does NOT include install details or cascade results:
```
vet ✅, race ✅, tests ✅, coverage: 52.7%, Tag: v1.2.3, Pushed ✅, Backup ✅
```
