# Plan: Publicación en ola paralela del workspace y cascada rápida

> Read AGENTS.md at the repo root before any change.
> **Finish by yourself:** implement every stage in order, commit after each stage, and never pause to ask permission or report progress. When the delivery check passes, commit and finish; if stuck for 30 minutes, stop and report every failing command and error. Never run `git reset`, `git restore`, `git checkout -- <file>` or `git stash` on your own work. Never write hashes or lines by hand in `go.mod` / `go.sum` (only `go get` and `go mod tidy` write them).

## Objetivo

Reducir el tiempo de publicación multi-repo en `webtyp/devflow` de >40–60 minutos a ~5–8 minutos eliminando trabajo redundante, sin añadir flags CLI:

1. **Una sola forma por defecto (`gopush 'msg'`):** publicar todos los repos sin publicar del workspace en una sola ola ordenada por niveles topológicos (`topologicalLevels`), seguida de **una única cascada consolidada al final** (en vez de N cascadas repetidas). `--no-cascade` o un `[tag]` explícito mantienen el alcance acotado al repo actual (y sus `replace` locales).
2. **Paralelismo automático por niveles topológicos:** ejecutar cada capa independiente en paralelo usando `GoTestHostSlots()` (ya existente en `gotest_queue.go` sobre `webtyp.com/device`, según CPU y RAM disponibles de la máquina). Sin flags `--jobs`.
3. **Gate rápido en cascada:** en `UpdateDependentModule` (dependientes que solo reciben un bump de `go.mod`), quitar `-no-cache` (Go invalida automáticamente solo los paquetes afectados) y pasar `-skip-race -no-badges`. Los repos realmente editados en la ola siguen corriendo `gotest` completo con `-race` y badges.
4. **Cero esperas muertas en proxy:** usar `GOPROXY=direct` en `WaitForVersionAvailable` y `go get`, y cachear `verifiedVersions` por ola para verificar cada `module@tag` una sola vez.

---

## Tools

```bash
export GOPRIVATE="webtyp.com/*,github.com/veltylabs/*"
export GOFLAGS="-mod=mod"
go install ./cmd/gotest
export PATH="$PATH:$(go env GOPATH)/bin"
```

---

## Ecosystem search

Se buscó en `webtyp/*` y `veltylabs/*`:
- `webtyp.com/device` (`v0.1.3`, ya en `devflow/go.mod`): `device.Detect()` y `Profile.Slots(memPerSlotGB, cpusPerSlot)` miden CPUs lógicas y RAM disponible del host (**reuse**).
- `webtyp.com/devflow` (`gotest_queue.go:GoTestHostSlots`, `cascade.go:topologicalSort`/`runCascadeWave`, `go_replaces_chain.go`, `go_mod.go:WaitForVersionAvailable`): `GoTestHostSlots()` ya encapsula `device.Detect()` con límites seguros `[1, 4]` (**reuse**).
- `webtyp.com/modfind` (`WorkspaceModules`, `WorkspaceRoot`): ya se usa en `devflow` para descubrir todos los módulos del workspace (**reuse**).
- Ningún otro repositorio necesita cambios; toda la mejora vive en `webtyp/devflow`.

---

## Design gate

### 1. Prior art
- **Turborepo** ([turborepo.com/docs/crafting-your-repository/running-tasks](https://turborepo.com/docs/crafting-your-repository/running-tasks)): ejecuta grafos de tareas por niveles topológicos en paralelo con cache por paquete afectado.
- **pnpm recursive (`pnpm -r`)** ([pnpm.io/cli/publish](https://pnpm.io/cli/publish)): agrupa paquetes del workspace por capas topológicas y procesa cada capa con concurrencia acotada, propagando fallos solo a dependientes de la rama rota.
- **Cargo workspace (`cargo publish --workspace`)** ([doc.rust-lang.org/cargo/commands/cargo-publish.html](https://doc.rust-lang.org/cargo/commands/cargo-publish.html)): un único comando publica todos los crates modificados del workspace en orden de dependencias sin requerir listar paquetes uno por uno.
- **Por qué encaja en `webtyp/devflow`:** `gopush 'msg'` se convierte en el único comando por defecto para publicar toda la ola pendiente del workspace + 1 cascada consolidada, con concurrencia auto-ajustada por `webtyp/device` (`GoTestHostSlots()`) y sin flags nuevos para humanos ni agentes.

### 2. Novice-name test
- `go_workspace_wave.go`: archivo que descubre y publica la ola completa del workspace por niveles topológicos.
- `topologicalLevels`: función privada en `cascade.go` que agrupa `[]CascadeNode` en capas de Kahn `[][]CascadeNode` (cada capa puede ejecutarse en paralelo).
- `buildWorkspacePublishWave`: función privada que descubre todos los repos sin publicar del workspace, omite sesiones `codejob` activas (`PhaseRunning`), construye el DAG global (`require` + `replace`) y devuelve niveles topológicos.
- `publishWorkspaceWave`: función privada que ejecuta los niveles en paralelo (`GoTestHostSlots()`), corta solo la rama afectada en fallo y devuelve los módulos publicados, fallidos y bloqueados.
- `TestOptions.SkipBadges`: campo exportado booleano en `TestOptions` (sigue exactamente el patrón de `SkipRace` y `SkipStories`).
- `verifiedVersions` / `verifiedMu`: cache thread-safe en `Go` para no re-consultar `go list -m` para el mismo `module@tag` dentro de una ola.

### 3. Complexity ledger
```text
Concepts the developer must learn   +0 / -1  (ya no decide qué repo publicar primero ni corre N gopush)
Files they must touch to do X       +0 / -0  (ninguno)
Lines at the call site              +0 / -N  (1 sola llamada gopush 'msg' para todo el workspace)
Ways to do the same thing           +0 / -0  (0 flags nuevos en gopush; --no-cascade/[tag] siguen siendo el escape)
```

### 4. Where does it belong
- **Coupling:** la capacidad de la máquina la calcula `webtyp/device` vía `GoTestHostSlots()` (ya en `gotest_queue.go`). `cascade.go` y `go_workspace_wave.go` solo piden el número de slots sin leer `/proc/meminfo` ni `runtime.NumCPU()`.
- **DRY:** `topologicalSort` delega en `topologicalLevels`; `runCascadeWave` y `publishWorkspaceWave` comparten la misma estrategia de niveles paralelos y `writeGateLog`; `WaitForVersionAvailable` y `go get` comparten `GOPROXY=direct`.
- **Zero debt:** no añade flags `--all` ni `--jobs` a `gopush`; elimina `-no-cache` del gate de cascada y elimina el bucle secuencial en `runCascadeWave`.

### 5. What does this change delete?
- Elimina `-no-cache` de la invocación del gate en `UpdateDependentModule` (`go_handler.go:753`).
- Elimina el cuerpo duplicado de Kahn en `topologicalSort` (pasa a aplanar `topologicalLevels`).
- Elimina la ejecución secuencial obligatoria nodo por nodo en `runCascadeWave`.

---

## Anti-footguns

- `webtyp/devflow` es tooling host/CLI: stdlib (`sync`, `os`, `path/filepath`, `strings`) es legítima aquí.
- **No romper los 8 tests que interceptan `"gotest"` en `command.Exec`** (`tests/depsonly_test.go`, `tests/nested_replaces_test.go`, `tests/dependents_guard_test.go`, `tests/go_handler_test.go`): `UpdateDependentModule` debe seguir invocando `gotest` a través de `command.RunInDir(depDir, "gotest", "-t", "60", "-skip-race", "-no-badges")`.
- **Data races bajo `gotest` (`-race`):** `runCascadeWave` y `publishWorkspaceWave` ejecutan goroutines por nivel. Todo acceso compartido (`publishedVersions`, `verifiedVersions`, `report.Entries`, `g.consoleOutput`, `failedSet`, `published`, ledger de fallos) DEBE ir protegido por `sync.Mutex`.
- **Determinismo de tests:** dentro de cada nivel paralelo, recolectar los resultados en un slice indexado por posición `levelResults := make([]..., len(level))` y fusionarlos en el orden del slice al terminar `wg.Wait()`, así el orden en `report.Entries` y `published` es 100% determinista aunque las goroutines terminen en distinto orden.
- **Repos git en submódulos:** `modfind.WorkspaceModules(searchPath)` devuelve tanto el módulo raíz de un repo como sus submódulos (`tests/`, `stories/`). En `buildWorkspacePublishWave`, agrupar cada módulo por su raíz de repo git (`git -C <dir> rev-parse --show-toplevel`) para nunca publicar un submódulo como si fuera un repo aparte.
- **No exportar símbolos solo para tests.** Todos los tests de `tests/workspace_wave_test.go` ejercitan `Go.Push`, `Go.RunCascade`, `Go.WaitForVersionAvailable` y `Go.UpdateDependentModule` por su API pública.

---

## APIs used (verificadas en el código actual)

| Symbol | Exact signature | File / Tag |
|---|---|---|
| `GoTestHostSlots` | `func GoTestHostSlots() int` | `gotest_queue.go` |
| `modfind.WorkspaceModules` | `func WorkspaceModules(root string) ([]Module, error)` | `webtyp.com/modfind@v0.0.11` |
| `command.Exec` | `var Exec func(name string, args ...string) *exec.Cmd` | `webtyp.com/command@v0.0.4` |
| `command.RunInDir` | `func RunInDir(dir, name string, args ...string) (string, error)` | `webtyp.com/command@v0.0.4` |
| `publishedTag` | `func publishedTag(dir string) (tag, why string)` | `go_replaces.go` |
| `directExternalReplaces` | `func directExternalReplaces(repoDir string) ([]ReplaceEntry, error)` | `go_replaces_chain.go` |
| `CodejobPhaseOf` | `func CodejobPhaseOf(dir string) CodejobPhase` | `go_handler.go` |
| `writeGateLog` | `func writeGateLog(depName, output string) string` | `go_handler.go` |
| `extractFirstFailure` | `func extractFirstFailure(output string) string` | `go_handler.go` |
| `dependentDisplayName` | `func dependentDisplayName(depDir string) string` | `go_handler.go` |

Si alguna firma difiere en el código actual, detente y repórtalo; nunca la adaptes adivinando.

---

## Etapa 1 — Diagrama de flujo y tests rojos (TDD)

**Archivos:**
- `docs/diagrams/GOPUSH_FLOW.md`
- `tests/workspace_wave_test.go` (nuevo)

### 1.1 Actualizar `docs/diagrams/GOPUSH_FLOW.md`

Añadir en `## Contract → tests` y en `## Main pipeline`:
- Ola global del workspace por defecto (`gopush 'msg'` sin `--no-cascade` ni tag explícito): descubre todos los repos sin publicar del workspace, omite sesiones `codejob` activas, construye el DAG global por niveles (`topologicalLevels`), ejecuta cada nivel en paralelo según `GoTestHostSlots()` (`webtyp/device`), corta solo la rama afectada en fallo, y dispara una única `runCascadeWave` consolidada al final.
- Gate rápido de cascada: `gotest -t 60 -skip-race -no-badges` (con cache de Go activa).
- `WaitForVersionAvailable` y `go get` usan `GOPROXY=direct`, y `verifiedVersions` evita re-verificar el mismo `module@tag` dentro de una ola.

### 1.2 Crear `tests/workspace_wave_test.go`

Escribir los 7 tests en `package devflow_test` (reusando `initChainRepo`, `remoteTags`, `newRealGoForDir` de `tests/replace_chain_test.go` y `goCommandsMocked` de `tests/own_replaces_test.go`):

```go
package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"webtyp.com/command"
	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func TestWorkspaceWave_PublishesAllUnpublishedReposInOneWave(t *testing.T) {
	root := t.TempDir()
	// Two independent unpublished sibling libs + app depending on both + clean external dependent
	libA, libARemote := initChainRepo(t, root, "liba", "github.com/test/liba", "", "v0.1.0")
	libB, libBRemote := initChainRepo(t, root, "libb", "github.com/test/libb", "", "v0.2.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/liba v0.1.0\n\tgithub.com/test/libb v0.2.0\n)\n\nreplace (\n\tgithub.com/test/liba => ../liba\n\tgithub.com/test/libb => ../libb\n)\n", "v0.3.0")
	// Clean external dependent requiring both liba and libb (no uncommitted work)
	initChainRepo(t, root, "consumer", "github.com/test/consumer",
		"module github.com/test/consumer\n\ngo 1.20\n\nrequire (\n\tgithub.com/test/liba v0.1.0\n\tgithub.com/test/libb v0.2.0\n)\n", "v0.4.0")

	_ = os.WriteFile(filepath.Join(libA, "edit.go"), []byte("package liba\n"), 0o644)
	_ = os.WriteFile(filepath.Join(libB, "edit.go"), []byte("package libb\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "edit.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, _ := newRealGoForDir(t, app)

	var mu sync.Mutex
	calls := map[string][]gitmod.DepBump{}
	g.SetCascadeProcessFn(func(node devflow.CascadeNode, bumps []gitmod.DepBump, rootCause string) (devflow.CascadeOutcome, error) {
		mu.Lock()
		calls[node.ModulePath] = append(calls[node.ModulePath], bumps...)
		mu.Unlock()
		return devflow.CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.4.1"}, nil
	})
	defer g.SetCascadeProcessFn(nil)

	if _, err := g.Push("feat: workspace wave", "", true, true, false, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, libARemote), "v0.1.1") {
		t.Errorf("liba must publish v0.1.1; got %s", remoteTags(t, libARemote))
	}
	if !strings.Contains(remoteTags(t, libBRemote), "v0.2.1") {
		t.Errorf("libb must publish v0.2.1; got %s", remoteTags(t, libBRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.3.1") {
		t.Errorf("app must publish v0.3.1; got %s", remoteTags(t, appRemote))
	}
	if got := len(calls["github.com/test/consumer"]); got != 2 {
		t.Errorf("consumer must receive both bumps in a single consolidated cascade pass; got %v", calls["github.com/test/consumer"])
	}
	if len(calls["github.com/test/liba"]) != 0 || len(calls["github.com/test/libb"]) != 0 || len(calls["github.com/test/app"]) != 0 {
		t.Errorf("wave repos must not be re-processed by cascade; calls=%v", calls)
	}
}

func TestWaitForVersionAvailable_UsesDirectProxyAndCachesPerWave(t *testing.T) {
	orig := command.Exec
	t.Cleanup(func() { command.Exec = orig })

	var calls int32
	var sawDirect int32
	command.Exec = func(name string, args ...string) *exec.Cmd {
		if name == "go" && len(args) >= 2 && args[0] == "list" && args[1] == "-m" {
			atomic.AddInt32(&calls, 1)
			// Use sh to inspect GOPROXY in the command's actual Env when Run executes
			return exec.Command("sh", "-c", `case "$GOPROXY" in *direct*) exit 0 ;; *) exit 1 ;; esac`)
		}
		return orig(name, args...)
	}
	_ = sawDirect

	g := newGoHandlerWithMockBackup(t, &MockGitClient{})
	g.SetRetryConfig(time.Millisecond, 2)

	if err := g.WaitForVersionAvailable("github.com/test/mod", "v1.2.3"); err != nil {
		t.Fatalf("expected GOPROXY=direct to be set; err=%v", err)
	}
	if err := g.WaitForVersionAvailable("github.com/test/mod", "v1.2.3"); err != nil {
		t.Fatalf("second cached call failed: %v", err)
	}
	if got := atomic.LoadInt32(&calls); got != 1 {
		t.Errorf("expected WaitForVersionAvailable to cache verified version and call go list once; got %d", got)
	}
}
```

Además escribir estos 5 tests en el mismo archivo `tests/workspace_wave_test.go`:

| Test | Setup | Call | Expected |
|---|---|---|---|
| `TestWorkspaceWave_FailureCutsOnlyAffectedBranch` | `good` (independiente, editado), `bad` (editado, `command.Exec` falla `go vet` en `bad`), `depBad` (requiere y reemplaza `bad`, editado). Todos en `root`. | `g.Push("feat: partial", "", false, true, false, true, false, false, root)` desde `good` | `good` se publica en su remote (`v0.1.1`); `bad` falla con log `/tmp/gopush-gate-bad.log`; `depBad` queda saltado/bloqueado (no se publica); `Push` retorna error resumiendo publicados, fallidos y bloqueados. |
| `TestWorkspaceWave_SkipsActiveCodejobReposInWorkspace` | `app` (editado) y `other` (editado + `docs/PLAN.md` con `STATUS: running`) en `root`. | `g.Push("feat: skip active", "", true, true, false, true, false, false, root)` desde `app` | `app` se publica normalmente; `other` no se publica y su aviso `codejob session active` aparece en consola. |
| `TestWorkspaceWave_NoCascadePublishesOnlyCurrentAndItsReplaces` | `app` (editado) y `unrelated` (editado, sin relación) en `root`. | `g.Push("feat: only here", "", true, true, true, true, false, false, root)` (`skipDependents=true`) desde `app` | `app` se publica; `unrelated` NO se publica. |
| `TestCascade_ParallelLevelsRespectOrderAndRaceFree` | `rootMod` → 4 módulos hermanos (`m1..m4`) → `final` (depende de `m1..m4`). `SetCascadeProcessFn` duerme 20ms, registra `maxConcurrent` y orden de finalización. | `g.RunCascade("github.com/test/root", "v1.0.0", "", tmp)` | Sin data races bajo `-race`; `final` recibe los 4 bumps después de que terminan `m1..m4`; `report.Entries` tiene los 5 módulos en orden determinista; si `devflow.GoTestHostSlots() > 1`, `maxConcurrent >= 2`. |
| `TestCascadeGate_UsesFastGotestFlags` | Dependiente limpio con `go.mod` requiriendo `github.com/test/lib v0.1.0`; `command.Exec` captura los args exactos pasados a `"gotest"`. | `g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/lib", NewVersion: "v0.1.1"}}, "feat: x")` | Los args de `"gotest"` contienen `-t`, `60`, `-skip-race`, `-no-badges` y NO contienen `-no-cache`. |

**Commit de etapa 1:** `test: add diagram and failing tests for workspace wave, parallel cascade and fast gate`

---

## Etapa 2 — `GOPROXY=direct`, cache `verifiedVersions` y gate rápido en cascada

**Archivos:**
- `gotest.go`
- `cmd/gotest/main.go`
- `go_handler.go`
- `go_mod.go`

### 2.1 `TestOptions.SkipBadges` y flags de `cmd/gotest/main.go`

1. En `gotest.go`:
   - En `type TestOptions struct` añadir `SkipBadges bool // omit README badge regeneration`.
   - En `runFullTestSuite` (alrededor de línea 558), envolver el bloque `// Badges` con `if !opts.SkipBadges { ... }`.
2. En `cmd/gotest/main.go`:
   - Añadir `skipRace := false` y `skipBadges := false`.
   - En el bucle de flags reconocer `-skip-race` (`skipRace = true`) y `-no-badges` (`skipBadges = true`), y pasarlos a `devflow.TestOptions{..., SkipRace: skipRace, SkipBadges: skipBadges}`.
   - Documentar ambas opciones en `usage()`.

### 2.2 Gate rápido y `GOPROXY=direct` en `go_handler.go` y `go_mod.go`

1. En `go_handler.go`:
   - Añadir a `type Go struct`:
     ```go
     verifiedMu       sync.Mutex
     verifiedVersions map[string]bool
     ```
   - Añadir helper privado `runGoGetWithRetry(dir, target string, attempts int, delay time.Duration) error` que ejecuta `go get <target>` con `cmd.Dir = dir` y `cmd.Env = append(os.Environ(), "GOPROXY=direct")` (reintentando `attempts` veces con `delay`). Usarlo en `UpdateDependentModule` tanto para submódulos como para `depDir`.
   - En `UpdateDependentModule` (línea ~753): cambiar
     ```go
     command.RunInDir(depDir, "gotest", "-t", "60", "-no-cache")
     ```
     por:
     ```go
     command.RunInDir(depDir, "gotest", "-t", "60", "-skip-race", "-no-badges")
     ```
2. En `go_mod.go`:
   - En `WaitForVersionAvailable(modulePath, version string) error`:
     - Consultar `g.verifiedVersions[target]` bajo `g.verifiedMu`; si ya es `true`, retornar `nil` de inmediato.
     - Ejecutar `cmd := command.Exec("go", "list", "-m", target)` con `cmd.Env = append(os.Environ(), "GOPROXY=direct")` y `cmd.CombinedOutput()`.
     - Al tener éxito, guardar `g.verifiedVersions[target] = true` bajo `g.verifiedMu` y retornar `nil`.

**Commit de etapa 2:** `perf: use GOPROXY=direct, cache verified versions and fast cascade gotest gate`

---

## Etapa 3 — Paralelismo automático por niveles topológicos (`cascade.go`)

**Archivo:** `cascade.go`

1. Implementar `topologicalLevels(nodes []CascadeNode) ([][]CascadeNode, error)`:
   - Misma lógica de Kahn que el actual `topologicalSort`, pero en cada iteración del bucle toma todo el `queue` actual (ordenado alfabéticamente) como una capa `level := make([]CascadeNode, 0, len(queue))` y construye `nextQueue` con los nodos cuyo `inDegree` llega a `0`, ordenando `nextQueue` alfabéticamente antes de la siguiente capa.
   - Si el total de nodos emitidos `!= len(nodes)`, retornar `nil, fmt.Errorf("cycle detected in dependency graph")`.
2. Hacer que `topologicalSort(nodes []CascadeNode) ([]CascadeNode, error)` llame a `topologicalLevels(nodes)` y aplane las capas en un solo `[]CascadeNode`.
3. En `runCascadeWave`:
   - Reemplazar la llamada a `buildDependentGraphForRoots` por `buildDependentLevelsForRoots` (o llamar `topologicalLevels` sobre los nodos devueltos).
   - Determinar `workers := GoTestHostSlots()` (automático según CPU y RAM vía `webtyp/device`; siempre `>= 1`).
   - Proteger `publishedVersions`, `g.consoleOutput`, `g.recordCascadeFailuresForNode` y `g.clearCascadeFailuresForNode` con un `var mu sync.Mutex`.
   - Para cada `level` en `levels`:
     - Crear `levelEntries := make([]CascadeEntry, len(level))` y un semáforo `sem := make(chan struct{}, min(len(level), workers))` + `var wg sync.WaitGroup`.
     - Lanzar cada nodo `(idx, node)` del nivel en su goroutine adquiriendo `sem`:
       - Leer `bumps` desde `publishedVersions` bajo `mu`.
       - Si `len(bumps) == 0`, asignar `levelEntries[idx] = CascadeEntry{ModulePath: node.ModulePath, Status: CascadeStatusSkipped, Detail: "no upstream bumps"}` y retornar.
       - Ejecutar `processor(node, bumps, rootCause)` fuera del mutex (aquí ocurre el trabajo pesado en paralelo).
       - Bajo `mu`: actualizar `publishedVersions`, llamar `recordCascadeFailuresForNode` o `clearCascadeFailuresForNode`, y guardar `levelEntries[idx]`.
     - Tras `wg.Wait()`, añadir `levelEntries` a `report.Entries` en orden `0..len(level)-1` (100% determinista).

**Commit de etapa 3:** `perf: parallelize cascade levels using webtyp/device GoTestHostSlots`

---

## Etapa 4 — Ola global del workspace por defecto (`go_workspace_wave.go` + `go_handler.go`)

**Archivos:**
- `go_workspace_wave.go` (nuevo)
- `go_handler.go`

### 4.1 `go_workspace_wave.go`

1. `gitRepoTopLevel(dir string) string`: ejecuta `git -C <dir> rev-parse --show-toplevel` y devuelve `filepath.Clean(out)` (si falla, devuelve `filepath.Clean(dir)`).
2. `buildWorkspacePublishWave(rootDir, searchPath string) (levels [][]CascadeNode, skippedActive []string, err error)`:
   - Descubre todos los módulos en `searchPath` con `modfind.WorkspaceModules(searchPath)`.
   - Agrupa por raíz de repo git (`top := gitRepoTopLevel(m.Dir)`): conserva solo el módulo raíz de cada repo (donde `filepath.Clean(m.Dir) == top`). Asegura que `absRoot` esté incluido aunque `searchPath` no lo liste.
   - Para cada repo `(repoDir, modPath)`:
     - Determina si necesita publicación: `_, why := publishedTag(repoDir)` (`why != ""`) **O** tiene algún `replace` externo vía `directExternalReplaces(repoDir)`.
     - Si no necesita publicación, omitir (si luego depende de algo publicado, lo atenderá la cascada consolidada al final).
     - Si `repoDir != absRoot && CodejobPhaseOf(repoDir) == PhaseRunning`: añadir `dependentDisplayName(repoDir)` a `skippedActive` y omitir.
     - Validar pre-flight que `directExternalReplaces(repoDir)` no apunte a directorios sin `go.mod` (error `errReplaceTargetMissing`).
     - Añadir a `waveNodes[modPath] = CascadeNode{Dir: repoDir, ModulePath: modPath}`.
   - Para cada nodo de `waveNodes`, calcular sus `DependsOn` dentro de `waveNodes`:
     - Unión de `g.getModuleDependencies(dir)` y `directExternalReplaces(dir)` (para raíz y `findSubModuleDirs(dir)`), filtrada a módulos presentes en `waveNodes` y distintos de sí mismo.
   - Ordenar con `topologicalLevels(nodes)`. Si hay ciclo, retornar `fmt.Errorf("%s: %w", errReplaceCyclePrefix, err)`.
3. `publishWorkspaceWave(message string, skipTests, skipRace, skipVerify bool, searchPath string) (published []publishedModule, failed []string, blocked []string, rootTag string, err error)`:
   - Llamar `levels, skippedActive, err := g.buildWorkspacePublishWave(g.rootDir, searchPath)`.
   - Si `err != nil`, retornar error.
   - Imprimir skipped por `codejob`: `⏭ <name> (codejob session active)`.
   - Calcular total de nodos y `workers := GoTestHostSlots()`. Imprimir encabezado compacto:
     `📋 Workspace wave: <total> repos in <len(levels)> levels (workers: <workers>)`
   - Mantener `failedByMod := map[string]string{}` (protegido con `sync.Mutex`) para propagar corte de rama solo a dependientes de un nodo fallido/bloqueado.
   - Para cada nivel en `levels`:
     - Ejecutar el nivel en paralelo con `min(len(level), workers)` workers:
       - Verificar bajo `mu` si algún `dep` en `node.DependsOn` está en `failedByMod`: si sí, marcar `node.ModulePath` en `failedByMod`, añadir a `blocked` e imprimir `📦 <name> → skipped (upstream failed: <dep>) ⏭`.
       - Si no, publicar el repo usando un `depHandler` con `isChainDependency = true`, `skipDependents = true`, `skipBackup = true`, salida capturada (1 línea en éxito, `writeGateLog` + línea `❌ (log: ...)` en fallo), manejando el caso de tag local sin pushear (`!hasPending && existingTag != ""`), y esperando con `g.WaitForVersionAvailable(node.ModulePath, tag)`.
       - Si el nodo es `absRoot`, guardar `rootTag = tag`.
       - Nota: si el nodo actual es `absRoot` y `g.git` ya estaba inyectado (ej. `MockGitClient` en tests), usar `g.git` para `absRoot` y `gitmod.NewGit()` para el resto de repos!
   - Al terminar todos los niveles, retornar `published, failed, blocked, rootTag, nil`.

### 4.2 Integrar en `go_handler.go`

En `Go.Push`:
- Cuando `!skipTag && !skipDependents && tag == "" && !g.keepReplaces && !g.isChainDependency && g.ModExists()`:
  1. Llamar `published, failed, blocked, rootTag, err := g.publishWorkspaceWave(message, skipTests, skipRace, skipVerify, searchPath)`.
  2. Si `err != nil`, retornar `gitmod.PushResult{}, err`.
  3. Si `len(published) > 0`:
     - Construir `roots` y `excludeDirs` con todos los módulos de `published` (y submódulos publicables de cada uno que tengan tag en HEAD).
     - Ejecutar **una única `g.runCascadeWave(roots, excludeDirs, message, searchPath)`**.
  4. Ejecutar `g.backup.Run()` (si `!skipBackup`) y `g.printAllBehindCascadeFailures()` (si `!skipBackup`).
  5. Si `len(failed) > 0`: retornar error resumiendo publicados, fallidos y bloqueados (sin revertir los repos sanos ya publicados).
  6. Si `len(published) == 0`: retornar `gitmod.PushResult{Summary: "Nothing to push"}, nil`.
  7. Retornar `gitmod.PushResult{Summary: fmt.Sprintf("✅ Workspace wave: %d published", len(published)), Tag: rootTag}, nil`.
- Cuando `skipDependents == true` (`--no-cascade`) o `tag != ""`: se mantiene exactamente el flujo focalizado del repo actual + `publishReplaceChain`.

**Commit de etapa 4:** `feat: publish workspace wave in parallel topological levels by default`

---

## Etapa 5 — Documentación y uso CLI

**Archivos:**
- `cmd/gopush/main.go`: actualizar `usage()` indicando que `gopush 'msg'` publica toda la ola pendiente del workspace en niveles topológicos paralelos (concurrencia automática vía `webtyp/device`) + una sola cascada consolidada, y que `--no-cascade` o un `[tag]` explícito limitan la publicación al repo actual.
- `docs/GOPUSH.md`: documentar la ola paralela del workspace por defecto, el corte por rama en fallos, el gate rápido de cascada (`-skip-race -no-badges` con cache) y `GOPROXY=direct`.
- `docs/ARCHITECTURE.md`: añadir `go_workspace_wave.go` y la integración con `GoTestHostSlots()` (`webtyp/device`).
- `README.md`: actualizar la línea de `gopush` y `gotest` (`-skip-race`, `-no-badges`).

**Commit de etapa 5:** `docs: update gopush CLI usage and docs for parallel workspace wave`

---

## Tabla de etapas

| Etapa | Foco | Archivos principales |
|---|---|---|
| 1 | Diagrama y tests rojos (TDD) | `docs/diagrams/GOPUSH_FLOW.md`, `tests/workspace_wave_test.go` |
| 2 | `GOPROXY=direct`, cache de versiones y gate rápido | `gotest.go`, `cmd/gotest/main.go`, `go_handler.go`, `go_mod.go` |
| 3 | Paralelismo automático por niveles en cascada | `cascade.go` |
| 4 | Ola global del workspace por defecto | `go_workspace_wave.go`, `go_handler.go` |
| 5 | Documentación y uso CLI | `cmd/gopush/main.go`, `docs/GOPUSH.md`, `docs/ARCHITECTURE.md`, `README.md` |

---

## Delivery check

Una entrega que no compila o cuyos tests no corrieron es una entrega fallida. Ejecutar antes de cerrar:

```bash
export GOPRIVATE="webtyp.com/*,github.com/veltylabs/*"
export GOFLAGS="-mod=mod"
go install ./cmd/gotest
export PATH="$PATH:$(go env GOPATH)/bin"
gotest
```

Criterios de aceptación:
- `gotest` termina con exit code `0` (vet, style, stdlib, race, coverage).
- `grep -rn '"-no-cache"' go_handler.go` → vacío en `UpdateDependentModule`.
- `grep -rn "docs/PLAN.md" README.md docs/GOPUSH.md docs/ARCHITECTURE.md` → vacío.
- `git diff --stat main` muestra únicamente los archivos previstos en la tabla de etapas.
