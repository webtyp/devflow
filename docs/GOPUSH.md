# gopush (universal)

Automated build and publish workflow. It automatically detects if the project is a Go module and applies the appropriate pipeline.

## Usage

```bash
gopush 'commit message' [tag]
```

`webtyp gopush 'commit message'` is the same command inside the `webtyp` program (`gopushcmd.Run`): its DEPLOY tab runs it when you say what you changed.

## Arguments

- **commit message**: Required. The message for the git commit.
- **tag**: Optional. The tag to create, `vX.Y.Z`. If not provided, it will be auto-generated.
- An option it does not know, or a tag that is not a version, publishes nothing.
- **--skip-race** or **-R**: Optional. Skip race detection tests (only applicable to Go projects).
- **--no-cascade**: Optional. Publish this module only; do not update dependent modules.
- **--keep-replaces**: Optional. Before it creates a tag, gopush reconciles this module's own `go.mod` and every nested module's (`tests/go.mod`, `stories/go.mod`); a replace pointing inside the repo (`=> ..`) is the repo's own module and stays. By default, local replaces pointing to unpublished sibling modules are auto-published first in topological order; `--keep-replaces` skips auto-publishing and tags anyway, knowing the `go.mod` only builds on this machine.

## Behavior

### For Go Projects (contains `go.mod`)

0. **CODEJOB protection**: `gopush` rejects publishing if there is an active `CODEJOB` session in the repo's `.env`, as publishing would move the base branch under the agent.
1. Verifies `go.mod`
2. **Hierarchical local `replace` chain** (default) or **Workspace wave** (`--workspace`):
   - **Default (`gopush 'msg'`):** publishes only the current repo and its own unpublished local `replace` chain (`publishReplaceChain`), then runs a single parallel `runCascadeWave` for modules that depend on them.
   - **Workspace wave (`gopush --workspace 'msg'`):** discovers all unpublished Go repositories across the workspace (`modfind.WorkspaceModules`, grouped by git repo root), skips repos with an active `CODEJOB` session (`running`) or broken external replaces, executes topological levels in parallel bounded by `GoTestHostSlots()` (`webtyp/device`), cuts only the affected `replace` branch on failure (saving full output to `/tmp/gopush-gate-<name>.log`), and runs one consolidated cascade at the end.
3. **Fast cascade gate & direct proxy**:
   - `WaitForVersionAvailable` and `go get` use `GOPROXY=direct`, and `verifiedVersions` caches each verified `module@tag` per wave.
   - Dependent updates run `gotest -t 60 -skip-race -no-badges` with Go's build cache active, while directly edited repos in the wave still run full `gotest` with `-race` and badges.
3. Runs `gotest` (vet, tests, race, coverage, badges)
3. **Internal submodules sync**: Any submodule inside the repo that depends on the parent module is automatically updated:
   - Ensures a relative `replace` points to the local parent.
   - Bumps the parent requirement to the next tag.
   - Runs `go mod tidy`.
   These changes are included in the same release commit.
4. Commits changes with your message
5. Creates/uses tag
6. Intelligent push: Pushes to remote (auto-pulls/rebases if remote is ahead).
6. Automatically installs binaries with version tag (if `cmd/` exists)
5.6. **Release tags admin-only (D42)**: after pushing a tag, gopush checks that the GitHub repository carries the `release-tags-admin-only` ruleset (only administrators create, move or delete `v*.*.*` tags; `gonew` creates it with the repository) and adds it when missing (`🔒 release-tags-admin-only`). A private repository of the free plan has nothing to enforce and is skipped; a check that fails is a warning, never a failed publish. When GitHub refuses a commit that changes `.github/workflows` over HTTPS because the `gh` token lacks the `workflow` scope, the push goes over SSH with your key: branch first, then the tag (C23).
6. **Release to the app's server (self-hosted apps)**: the project's `.env` says how (`DEPLOY_MODE`, written by `webtyp` when it starts or chosen in its DEPLOY tab); gopush prints the mode and never changes it.

   - **`local-network` and `tailscale`**: this computer builds the version from its tag, signs it with your key (in your keyring, made the first time) and sends it to the server over SSH, at `LAN_ADDRESS` or at `SERVER_SSH`. Because nobody else will deliver it, gopush asks the server **before** the tests: if it is off, or does not know this computer's key, gopush stops and nothing is published. Open the DEPLOY tab to prepare it or to choose another mode.
   - **`github-tailscale`**: GitHub builds it, as described next.

   When `config/deploy.go` declares `Target: selfupdate.Server` and GitHub builds, gopush opens the project's `deploy.Deployment` (`webtyp.com/devflow/deployment`, the same one the DEPLOY tab of webtyp uses). The tag it just pushed starts the app's `.github/workflows/release.yml` on GitHub, which builds the image and signs the Release keyless (D41): nothing is built or signed on this machine. The first time, the workflow file is missing: gopush writes it (`gorelease.AppReleaseWorkflow`) and names it; it goes out with the next gopush, because GitHub runs only the workflow the tag contains. Before that, gopush asks the server over SSH what only a person can give (`SERVER_SSH` not set yet, the server off, the server not prepared yet (the DEPLOY tab does it, `SERVER_ADMIN`), a new server without its GitHub token): nothing is released then, the line names it and gopush still succeeds, because the code is already published. With nothing missing, gopush **waits** for the run (it asks every 10 s, up to 20 min) and then installs the version: `ssh <SERVER_SSH> sudo -n /usr/local/bin/selfupdate install <owner/repo>` with your SSH key, printing each line. `SERVER_SSH` and the optional `LAN_ADDRESS` (the address the app is published on) are read from the project's `.env` (configuration, not secrets); a new server gets its keys through that command's standard input, never as arguments. It says `✅ Release <tag> installed on the server` only when the server confirms that version; if GitHub could not build it, or the server took it back because it did not answer, gopush fails with the reason. Cascade dependents and replace-chain dependencies never release.
7. Finds dependent modules in search path (default: outermost workspace root containing `*.code-workspace`, or `..` when there is none)
8. **Consolidated cascade**: runs a single `runCascadeWave` pass for all modules published in the chain (root, auto-published `replace` dependencies, and publishable submodules), so shared external dependents receive all bumps in one update. Every module that depends on them, directly or through another dependent, is processed in dependency order:
   - **Guard check**: If the dependent has an active `CODEJOB` session, it is **skipped** (the repo is NOT touched at all: no `go.mod` write, no `go get`, no tests). If it has local `replace`s for OTHER modules (in the root `go.mod` or in a nested one) (unrelated to the ones just published), the bump still lands: `go.mod`/`go.sum` are updated, tested and committed, but **without a tag** and without propagating to further dependents (deps-only) — replaces on unrelated modules are left untouched. Before a deps-only commit, the dependent's last commit is checked out in a temporary worktree (system temp directory, never inside the workspace; relative replaces leaving the repository are made absolute there) with only the new `go.mod`/`go.sum` and `go vet ./...` runs there (root and test submodules): if it does not compile — the bump needs the developer's uncommitted work — nothing is committed, `go.mod`/`go.sum` are restored and the cascade reports `deps only would not compile without the uncommitted changes: <first error>`.
   - If up-to-date and no `replace` to remove, it is **skipped** (repo untouched).
   - Waits for each version before using it; a version that never appears is a failure of that dependent, recorded in the ledger
   - Removes the replace of the published module from the root `go.mod` and every nested `go.mod` and pins the require to the published version (`go mod edit -dropreplace -require`) before `go get`
   - Runs `go get module@tag` and `go mod tidy`
   - **Uncommitted `go.mod`/`go.sum`**: a dependent whose `go.mod` or `go.sum` already has the developer's own uncommitted edits is **skipped** before anything is written (`📦 app → skip (go.mod has uncommitted changes) ⏭`): an automatic deps-only commit would carry those edits with it, and a failed gate would discard them.
   - **Revert on failure**: If the update fails at any step (`go get`, `go mod tidy`, the gate, the deps-only check), `go.mod`/`go.sum` (and those of test submodules) are put back **byte for byte** from a snapshot taken before the first write. `git checkout` is never used: it reverted nothing when `go.sum` did not exist and would also throw away edits made before the attempt.
   When a dependent's gate fails, the line names every failing stage of its `gotest` summary and points to the full output: `📦 auth/tests → wasm ❌ (log: /tmp/gopush-gate-auth-tests.log)`. Its `go.mod`/`go.sum` are restored; reproduce with `gotest` in that directory after `go get <module>@<version>`.
   Each failure is recorded in the ledger (`$XDG_CACHE_HOME/devflow/cascade_failures.json`, fallback `~/.cache/devflow/cascade_failures.json`). At the end of every `gopush` run, open failures are shown:
   ```
   Behind after failed cascades:
     <module> needs <dependency>@<version>
   ```
   An entry is automatically cleared when the module later updates and publishes, or reaches `>= Version`. An entry whose folder no longer has a `go.mod` (the repo was moved or deleted) leaves the ledger too.
   A nested module the cascade publishes from its own folder (`auth/stories`) gets `<folder>/<version>` besides the plain tag: Go finds a nested module only under that name. Private folders (`tests/`) are not tagged.
   - If no other replaces exist: auto-publish dependent.
   - Dependent results print in real-time to the console.
9. Executes backup (asynchronous)

### For Non-Go Projects

1. Commits changes with your message
2. Creates/uses tag
3. Intelligent push: Pushes to remote (auto-pulls/rebases if remote is ahead).
4. Executes backup (asynchronous)

See: [GOPUSH_FLOW.md](diagrams/GOPUSH_FLOW.md)

## Output

**Go Project Success:**
```
✅ vet ok, ✅ tests stdlib ok, ✅ race detection ok, ✅ coverage: 71%, ✅ Tag: v1.0.1, ✅ Pushed ok
```

**Non-Go Project Success:**
```
✅ Tag: v0.1.0, ✅ Pushed ok
```

## Examples

```bash
# Simple push
gopush 'feat: new feature'

# With specific tag
gopush 'fix: critical bug' 'v2.1.3'
```

## Exit codes

- `0` - Success
- `1` - Tests failed, git operation failed, or verification failed

## Note: Special characters in commit messages

When your commit message contains backticks (`` ` ``), `$`, or other shell special characters, use **single quotes** to prevent shell interpretation:

```bash
# ❌ Backticks will fail (shell tries to execute as commands)
gopush "feat: Add `afterLine` parameter"

# ✅ Use single quotes
gopush 'feat: Add `afterLine` parameter'

# ✅ Or escape backticks
gopush "feat: Add \`afterLine\` parameter"
```

## One publication at a time

Two publications at once write the same `go.mod` files and test half-written versions, so they queue. A
`gopush` (any mode) or a publication made by `codejob` that arrives while another runs waits for its turn,
in order of arrival, and says who is ahead:

```
⏳ another publication is running: /home/me/time: gopush fix: x (PID 4242, since 10:31) — 1 ahead of you, waiting for your turn
▶ your turn
```

There is no daemon: each waiting process keeps a locked file in the user cache directory
(`devflow/publish_queue`), so one that is killed leaves the queue by itself. `Ctrl-C` leaves it too. On
Windows there is no queue.

## Interrupting a cascade

`Ctrl-C`, `SIGTERM` or a closed terminal put back the `go.mod`/`go.sum` of the dependents being updated at
that moment. What was already published stays published; `gopush --cascade-only` or `--catch-up` finishes the
rest. A `kill -9` cannot be caught and leaves them as they were being written.

## Catch-up (`gopush --catch-up`)

Moves the whole workspace up to date in one pass, without publishing anything of your own. Use it when
modules were left behind, instead of running `gopush` repo by repo.

- Every module is visited **once**, after the modules it depends on, and receives the latest tag of
  **everything** it requires in the same step — not only what was just published.
- Each one passes the same gate as a cascade and, when green, is published; the modules after it receive
  that new version.
- A module with uncommitted work is not touched, and a local `replace` is never dropped. Both are listed,
  and the command exits with an error that says how many stayed behind.
- It takes no commit message.
