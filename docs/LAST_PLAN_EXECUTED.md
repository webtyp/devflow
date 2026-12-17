# Plan: Publicación automática en orden jerárquico de `replace` locales

> Read AGENTS.md at the repo root before any change.
> **Finish by yourself:** implement every stage in order, commit after each stage, and never pause to ask permission or report progress. When the delivery check passes, commit and finish; if stuck for 30 minutes, stop and report every failing command and error. Never run `git reset`, `git restore`, `git checkout -- <file>` or `git stash` on your own work. Never write hashes or lines by hand in `go.mod` / `go.sum` (only `go get` and `go mod tidy` write them).

## Objetivo

Cuando un desarrollador o agente ejecuta la publicación sobre un módulo cuyo `go.mod` (o el de un submódulo como `tests/go.mod` o `stories/go.mod`) contiene `replace` locales hacia módulos sin publicar, la herramienta debe:

1. Descubrir transitivamente todos los módulos locales reemplazados sin publicar (desde el módulo actual hacia sus dependencias).
2. Validar pre-flight toda la cadena antes de publicar nada (sin ciclos, directorios y `go.mod` válidos, ninguna sesión activa `PhaseRunning`).
3. Publicar la cadena en orden topológico (hojas primero → raíz al final), con **salida compacta** (una línea resumen por módulo; log detallado en `/tmp/gopush-gate-<name>.log` solo si falla) para minimizar el consumo de tokens de los agentes.
4. Ejecutar **una única cascada consolidada al final** con todos los módulos publicados en la cadena, evitando re-testear y re-tagear dependientes externos compartidos.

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

Se buscó en `webtyp/*` y `veltylabs/*` soporte de descubrimiento de módulos y orden topológico:
- `webtyp.com/modfind` (`WorkspaceModules`, `WorkspaceRoot`): ya se usa en `devflow` para descubrir módulos del workspace (**reuse**).
- `webtyp.com/devflow` (`cascade.go:topologicalSort`, `go_replaces.go:publishedTag`, `GoModHandler.GetReplacePaths`, `go_handler.go:writeGateLog`, `CodejobPhaseOf`): toda la mecánica de grafo topológico, inspección de `replace`, estado de publicación git y logs de fallo ya existe aquí (**reuse / extend**).
- `webtyp.com/dataimport` tiene un orden topológico específico de pasos de importación de datos; no aplica al grafo de módulos Go.
- Ningún otro repositorio necesita cambios; esta responsabilidad pertenece por completo a `webtyp/devflow`.

---

## Design gate

### 1. Prior art
- **cargo-release** ([docs/reference.md](https://github.com/crate-ci/cargo-release/blob/main/docs/reference.md)): resuelve el DAG de dependencias locales del workspace y publica automáticamente en orden topológico (hojas primero), reemplazando rutas locales por versiones publicadas antes de publicar cada consumidor.
- **pnpm publish -r** ([pnpm.io/cli/publish](https://pnpm.io/cli/publish)): publica paquetes del workspace en orden topológico por defecto y convierte referencias `workspace:*` a versiones concretas.
- **Lerna publish** ([lerna/commands/publish](https://github.com/lerna/lerna/tree/main/libs/commands/publish)): ordena paquetes topológicamente por defecto antes de publicar sin requerir flags manuales.
- **Por qué difiere `webtyp/devflow`:** en Go multi-repo no existe un único manifest de workspace que liste todos los repos a publicar; los repos viven como checkouts hermanos y la intención de cambio conjunto se declara explícitamente mediante `replace` locales en `go.mod` (y submódulos `tests/go.mod`, `stories/go.mod`). Partir desde los `replace` locales del módulo actual evita publicar trabajo WIP de repos ajenos del workspace y luego consolida la cascada hacia los dependientes externos en una sola pasada.

### 2. Novice-name test
Todos los símbolos nuevos son privados del paquete `devflow` (no amplían la superficie pública ni añaden flags CLI):
- `go_replaces_chain.go`: archivo que resuelve y publica la cadena de `replace` locales.
- `buildUnpublishedReplaceGraph`: construye el grafo transitivo de `replace` locales sin publicar y devuelve `[]CascadeNode` en orden topológico hojas → padres.
- `publishReplaceChain`: valida pre-flight y publica cada dependencia local sin publicar en orden topológico antes del módulo raíz.
- `buildDependentGraphForRoots`: generaliza `BuildDependentGraph` para múltiples módulos raíz publicados en una misma ola.
- `runCascadeWave`: generaliza `RunCascade` para propagar múltiples módulos raíz en una sola cascada consolidada.
- `publishedModule`: struct privado `{dir, modulePath, tag string}` para los módulos publicados en la cadena.
- `isChainDependency`: campo bool en `Go` que marca una publicación hija dentro de una cadena para evitar recursión duplicada y suprimir la salida verbosa de tests en éxito.

### 3. Complexity ledger
```text
Concepts the developer must learn   +0 / -1  (ya no debe calcular manualmente el orden de publicación)
Files they must touch to do X       +0 / -0  (ninguno; usa los replace existentes en go.mod)
Lines at the call site              +0 / -N  (1 sola invocación en vez de N cd + invocaciones)
Ways to do the same thing           +0 / -0  (mismo comando; comportamiento automático por defecto)
```

### 4. Where does it belong
- **Coupling:** `webtyp/devflow` ya posee `Go.Push`, `GoModHandler`, `reconcileOwnReplaces` y `cascade.go`. Ninguna otra librería debe conocer el grafo de publicación.
- **DRY:** reutiliza `topologicalSort` (de `cascade.go`), `GoModHandler.GetReplacePaths` (de `go_mod.go`), `publishedTag` y `pinRequire` (de `go_replaces.go`), `writeGateLog` y `extractFirstFailure` (de `go_handler.go`), y `CodejobPhaseOf`. No duplica el algoritmo de Kahn ni la detección de submódulos.
- **Zero debt:** no añade flags redundantes ni deja un camino paralelo de cascada; `BuildDependentGraph` y `RunCascade` delegan directamente en `buildDependentGraphForRoots` y `runCascadeWave`.

### 5. What does this change delete?
- Elimina la necesidad de rechazar por defecto en `Go.Push` cuando un `replace` local apunta a un módulo sin publicar (sin `--keep-replaces`). `reconcileOwnReplaces()` mantiene su guarda como invariante de seguridad por si se llama aislada o tras una anomalía, pero el flujo normal de `Go.Push` resuelve y publica la cadena automáticamente antes de llegar a `reconcileOwnReplaces()`.
- Reemplaza los dos tests en `tests/own_replaces_test.go` que afirmaban el rechazo antiguo (`TestOwnReplaces_UnpublishedModuleRefusesToTag` y `TestOwnReplaces_TestModuleUnpublishedRefusesToTag`) por la cobertura del nuevo contrato en `tests/replace_chain_test.go` y `tests/own_replaces_test.go`.

---

## Anti-footguns

- `webtyp/devflow` es tooling de CLI/backend: la stdlib (`os`, `path/filepath`, `strings`, `fmt`) es legítima aquí. No sustituirla por paquetes WASM.
- **Nunca exportar un símbolo solo para un test.** Todos los tests de `tests/replace_chain_test.go` deben ejercitar `Go.Push` y `Go.RunCascade` a través de su API pública, usando repos git reales con bare remotes bajo `t.TempDir()` y stubbeando solo `command.Exec` para los comandos `go` que no sean `go mod edit` (mismo patrón que `tests/own_replaces_test.go`).
- **Caso borde crítico — tag local sin pushear:** si una dependencia en la cadena tiene árbol limpio y `HEAD` ya tiene un tag local pero `publishedTag` reporta `"tag <t> is not pushed"`, `depHandler.Push` no debe devolver `"Nothing to push"` silenciosamente: debe pushear ese tag existente con `depGit.PushWithTags(existingTag)` y devolver ese tag en el resultado.
- **Caso borde crítico — `replace` a un submódulo o al mismo repo:** un `replace` cuyo `LocalPath` esté dentro del propio repo (`e.LocalPath == root || strings.HasPrefix(e.LocalPath, root + sep)`) NO es una dependencia externa; se ignora igual que en `reconcileOwnReplaces()`.
- **No tocar `cmd/gopush/main.go` salvo si falta algo:** la CLI no cambia de flags ni firma (`gopush 'msg' [tag]`).

---

## APIs used (internas y de `webtyp.com/git`)

| Symbol | Exact signature | File / Tag |
|---|---|---|
| `gitmod.NewGit` | `func NewGit() (*Git, error)` | `webtyp.com/git@v0.0.11` |
| `gitmod.Git.SetRootDir` | `func (g *Git) SetRootDir(path string)` | `webtyp.com/git@v0.0.11` |
| `gitmod.Git.PushWithTags` | `func (g *Git) PushWithTags(tag string) (bool, error)` | `webtyp.com/git@v0.0.11` |
| `gitmod.GitClient` | interface con `HasPendingChanges`, `Push`, `PushWithTags`, `SetRootDir`, etc. | `webtyp.com/git@v0.0.11` |
| `topologicalSort` | `func topologicalSort(nodes []CascadeNode) ([]CascadeNode, error)` | `cascade.go` |
| `GoModHandler.GetReplacePaths` | `func (m *GoModHandler) GetReplacePaths() ([]ReplaceEntry, error)` | `go_mod.go` |
| `publishedTag` | `func publishedTag(dir string) (tag, why string)` | `go_replaces.go` |
| `findSubModuleDirs` | `func findSubModuleDirs(root string) []string` | `gotest.go` |
| `CodejobPhaseOf` | `func CodejobPhaseOf(dir string) CodejobPhase` | `go_handler.go` |
| `writeGateLog` | `func writeGateLog(depName, output string) string` | `go_handler.go` |
| `extractFirstFailure` | `func extractFirstFailure(output string) string` | `go_handler.go` |
| `dependentDisplayName` | `func dependentDisplayName(depDir string) string` | `go_handler.go` |
| `Go.WaitForVersionAvailable` | `func (g *Go) WaitForVersionAvailable(modulePath, version string) error` | `go_mod.go` |

Si alguna firma difiere en el código actual, detente y repórtalo; nunca la adaptes adivinando.

---

## Etapa 1 — Diagrama de flujo y contratos (TDD: diagrama primero)

**Archivo:** `docs/diagrams/GOPUSH_FLOW.md`

1. Actualizar la tabla `## Contract → tests` añadiendo las filas del nuevo contrato:
   - Cadena de `replace` locales (lineal y diamante): descubre dependencias sin publicar transitivamente (raíz y submódulos `tests/go.mod`), ordena hojas → raíz, publica cada una con su propio auto-tag, espera disponibilidad y fija el tag en el consumidor → `TestReplaceChain_LinearOrder`, `TestReplaceChain_DiamondOrder`, `TestReplaceChain_SubmoduleReplacePublishedFirst`.
   - Pre-flight antes de publicar nada: ciclo de `replace`, ruta inexistente/sin `go.mod`, o dependencia con sesión activa `PhaseRunning` abortan sin publicar ningún repo → `TestReplaceChain_CycleAbortsBeforePublishing`, `TestReplaceChain_MissingTargetAbortsBeforePublishing`, `TestReplaceChain_ActiveSessionAbortsBeforePublishing`.
   - Tag explícito y mensaje: el mensaje se reutiliza en dependencias con cambios; el tag explícito solo aplica al repo raíz; dependencia limpia con tag local sin pushear solo pushea el tag → `TestReplaceChain_ExplicitTagAppliesOnlyToRoot`, `TestReplaceChain_UnpushedLocalTagPushesWithoutNewCommit`.
   - Fallo intermedio y salida compacta: si una dependencia falla tests, detiene la cadena, guarda el log en `/tmp/gopush-gate-<name>.log` y reporta publicados, fallido y pendientes; en éxito emite una línea compacta por repo → `TestReplaceChain_MidChainFailureStopsAndReports`.
   - Cascada consolidada: todos los módulos publicados en la cadena disparan una sola cascada al final; un dependiente externo común recibe todos los bumps juntos en una sola llamada → `TestReplaceChain_ConsolidatedCascadeSinglePass`.
2. Añadir al `flowchart TD` de `## Main pipeline` el bloque entre `go mod verify` y `reconcileOwnReplaces`:
   - `¿skipTag || keepReplaces?` → No → `buildUnpublishedReplaceGraph` (pre-flight: ciclos, paths, sesión activa) → si hay dependencias: imprimir `📋 Publish order: ...`, publicar cada dependencia en orden topológico (salida compacta, `WaitForVersionAvailable`), y al publicar la raíz ejecutar `runCascadeWave` consolidada para todos los módulos publicados.
3. Añadir una sección breve `## Replace chain output (compact)` mostrando el formato de salida:
   ```text
   📋 Publish order: dom → layout → app
   📦 dom → v0.1.1 ✅
   📦 layout → v0.1.1 ✅
   ```

**Commit de etapa 1:** `docs: document hierarchical replace chain flow in GOPUSH_FLOW`

---

## Etapa 2 — Tests rojos (TDD)

**Archivos:**
- `tests/replace_chain_test.go` (nuevo)
- `tests/own_replaces_test.go` (actualizar 2 tests cuyo contrato cambia)

### 2.1 Helper y primeros tests compilables en `tests/replace_chain_test.go`

Crear `tests/replace_chain_test.go` en `package devflow_test` con un helper `chainRepo` que crea repos git reales con bare remote en `t.TempDir()` (sin tocar red ni `$HOME`), usando `goCommandsMocked(t)` de `tests/own_replaces_test.go` (mismo paquete `devflow_test`):

```go
package devflow_test

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"webtyp.com/devflow"
	gitmod "webtyp.com/git"
)

func initChainRepo(t *testing.T, root, name, modPath, goModBody, initialTag string) (dir, remote string) {
	t.Helper()
	remote = filepath.Join(root, name+".git")
	dir = filepath.Join(root, name)
	for _, d := range []string{remote, dir} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatalf("mkdir %s: %v", d, err)
		}
	}
	runGit := func(d string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-C", d}, args...)...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v in %s: %v\n%s", args, d, err, out)
		}
	}
	runGit(remote, "init", "--bare", "-b", "main")
	runGit(dir, "init", "-b", "main")
	runGit(dir, "config", "user.name", "Test")
	runGit(dir, "config", "user.email", "t@t.com")
	if goModBody == "" {
		goModBody = "module " + modPath + "\n\ngo 1.20\n"
	}
	if err := os.WriteFile(filepath.Join(dir, "go.mod"), []byte(goModBody), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name+".go"), []byte("package "+name+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit(dir, "add", ".")
	runGit(dir, "commit", "-m", "init")
	runGit(dir, "remote", "add", "origin", remote)
	if initialTag != "" {
		runGit(dir, "tag", initialTag)
		runGit(dir, "push", "origin", "main", "--tags")
	} else {
		runGit(dir, "push", "origin", "main")
	}
	return dir, remote
}

func remoteTags(t *testing.T, remote string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", remote, "tag", "--list").CombinedOutput()
	if err != nil {
		t.Fatalf("git tag in %s: %v\n%s", remote, err, out)
	}
	return strings.TrimSpace(string(out))
}

func newRealGoForDir(t *testing.T, dir string) (*devflow.Go, *[]string) {
	t.Helper()
	git, err := gitmod.NewGit()
	if err != nil {
		t.Fatalf("NewGit: %v", err)
	}
	git.SetRootDir(dir)
	g := newGoHandlerWithMockBackup(t, git)
	g.SetRootDir(dir)
	var lines []string
	g.SetConsoleOutput(func(s string) { lines = append(lines, s) })
	return g, &lines
}

func TestReplaceChain_LinearOrder(t *testing.T) {
	root := t.TempDir()
	dom, domRemote := initChainRepo(t, root, "dom", "github.com/test/dom", "", "v0.1.0")
	layout, layoutRemote := initChainRepo(t, root, "layout", "github.com/test/layout",
		"module github.com/test/layout\n\ngo 1.20\n\nrequire github.com/test/dom v0.1.0\n\nreplace github.com/test/dom => ../dom\n", "v0.2.0")
	app, appRemote := initChainRepo(t, root, "app", "github.com/test/app",
		"module github.com/test/app\n\ngo 1.20\n\nrequire github.com/test/layout v0.2.0\n\nreplace github.com/test/layout => ../layout\n", "v0.3.0")

	// Uncommitted edits across all three repos
	_ = os.WriteFile(filepath.Join(dom, "change.go"), []byte("package dom\n"), 0o644)
	_ = os.WriteFile(filepath.Join(layout, "change.go"), []byte("package layout\n"), 0o644)
	_ = os.WriteFile(filepath.Join(app, "change.go"), []byte("package app\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, app)()
	g, lines := newRealGoForDir(t, app)

	if _, err := g.Push("feat: chain publish", "", true, true, true, true, false, false, root); err != nil {
		t.Fatalf("Push failed: %v", err)
	}

	if !strings.Contains(remoteTags(t, domRemote), "v0.1.1") {
		t.Errorf("dom must be published first at v0.1.1; tags: %s", remoteTags(t, domRemote))
	}
	if !strings.Contains(remoteTags(t, layoutRemote), "v0.2.1") {
		t.Errorf("layout must be published second at v0.2.1; tags: %s", remoteTags(t, layoutRemote))
	}
	if !strings.Contains(remoteTags(t, appRemote), "v0.3.1") {
		t.Errorf("app must be published last at v0.3.1; tags: %s", remoteTags(t, appRemote))
	}

	layoutMod, _ := os.ReadFile(filepath.Join(layout, "go.mod"))
	if strings.Contains(string(layoutMod), "replace github.com/test/dom") || !strings.Contains(string(layoutMod), "github.com/test/dom v0.1.1") {
		t.Errorf("layout go.mod must drop replace and pin dom v0.1.1:\n%s", layoutMod)
	}
	appMod, _ := os.ReadFile(filepath.Join(app, "go.mod"))
	if strings.Contains(string(appMod), "replace github.com/test/layout") || !strings.Contains(string(appMod), "github.com/test/layout v0.2.1") {
		t.Errorf("app go.mod must drop replace and pin layout v0.2.1:\n%s", appMod)
	}

	joined := strings.Join(*lines, "\n")
	if !strings.Contains(joined, "Publish order:") {
		t.Errorf("expected compact publish order header in output, got:\n%s", joined)
	}
}

func TestReplaceChain_CycleAbortsBeforePublishing(t *testing.T) {
	root := t.TempDir()
	a, aRemote := initChainRepo(t, root, "moda", "github.com/test/moda",
		"module github.com/test/moda\n\ngo 1.20\n\nreplace github.com/test/modb => ../modb\n", "v0.1.0")
	b, bRemote := initChainRepo(t, root, "modb", "github.com/test/modb",
		"module github.com/test/modb\n\ngo 1.20\n\nreplace github.com/test/moda => ../moda\n", "v0.1.0")
	_ = os.WriteFile(filepath.Join(a, "wip.go"), []byte("package moda\n"), 0o644)
	_ = os.WriteFile(filepath.Join(b, "wip.go"), []byte("package modb\n"), 0o644)

	goCommandsMocked(t)
	defer testChdir(t, a)()
	g, _ := newRealGoForDir(t, a)

	_, err := g.Push("feat: cycle", "", true, true, true, true, false, false, root)
	if err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("expected cycle error, got: %v", err)
	}
	if strings.Contains(remoteTags(t, aRemote), "v0.1.1") || strings.Contains(remoteTags(t, bRemote), "v0.1.1") {
		t.Error("cycle must abort pre-flight before publishing any repo")
	}
}
```

### 2.2 Resto de tests obligatorios en `tests/replace_chain_test.go`

Escribir también estos tests (setup → call → expected):

| Test | Setup | Call | Expected |
|---|---|---|---|
| `TestReplaceChain_DiamondOrder` | `app` reemplaza `layout` y `auth`; ambos reemplazan `dom`; los 4 tienen cambios sin commitear. | `g.Push("feat: diamond", "", true, true, true, true, false, false, root)` en `app` | `dom` se publica una sola vez antes que `layout` y `auth`; `layout` y `auth` fijan `dom` y se publican antes que `app`; `app` fija ambos y se publica al final. |
| `TestReplaceChain_SubmoduleReplacePublishedFirst` | `app/go.mod` limpio, `app/tests/go.mod` reemplaza `../lib` (que tiene cambios sin commitear) y `=> ..`. | `g.Push("feat: sub", "", true, true, true, true, false, false, root)` en `app` | `lib` se publica primero; `app/tests/go.mod` elimina el `replace` de `lib`, fija su tag y conserva `replace github.com/test/app => ..`. |
| `TestReplaceChain_ExplicitTagAppliesOnlyToRoot` | `app` reemplaza `lib` (con cambios sin commitear, tag previo `v0.1.0`); `app` tiene tag previo `v1.0.0`. | `g.Push("feat: release", "v2.0.0", true, true, true, true, false, false, root)` en `app` | `lib` recibe `v0.1.1` (auto-generado); `app` recibe `v2.0.0`. |
| `TestReplaceChain_UnpushedLocalTagPushesWithoutNewCommit` | `lib` tiene árbol limpio y tag local `v0.1.1` que NO existe en `origin`; `app` reemplaza `lib`. | `g.Push("feat: push tag", "", true, true, true, true, false, false, root)` en `app` | `lib` pushea `v0.1.1` a `origin` sin crear nuevo commit; `app` fija `lib v0.1.1` y se publica. |
| `TestReplaceChain_MissingTargetAbortsBeforePublishing` | `app` reemplaza `dom` (válido, con cambios) y `ghost => ../does-not-exist`. | `g.Push("feat: missing", "", true, true, true, true, false, false, root)` en `app` | Retorna error mencionando `ghost` / `does-not-exist` y `dom` NO se publica (pre-flight). |
| `TestReplaceChain_ActiveSessionAbortsBeforePublishing` | `app` reemplaza `dom` (con cambios) y `layout` (con `docs/PLAN.md` que tiene `STATUS: running`). | `g.Push("feat: blocked", "", true, true, true, true, false, false, root)` en `app` | Retorna error mencionando `layout` y sesión activa; `dom` NO se publica (pre-flight). |
| `TestReplaceChain_MidChainFailureStopsAndReports` | `dom` ← `layout` ← `app` con cambios; `command.Exec` falla `go vet` solo cuando `cmd.Dir` es `layout` (con `skipTests=false`). | `g.Push("feat: fail mid", "", false, true, true, true, false, false, root)` en `app` | `dom` queda publicado; el error nombra a `layout`, la ruta del log `/tmp/gopush-gate-layout.log` y a `app` como pendiente; `app` NO se publica. |
| `TestReplaceChain_ConsolidatedCascadeSinglePass` | `dom` ← `layout` ← `app` (los 3 con cambios y `replace`), más `forms` (externo que requiere `dom` y `layout`). Se inyecta `g.SetCascadeProcessFn` que registra cada llamada `(node.ModulePath, bumps)`. | `g.Push("feat: wave", "", true, true, false, true, false, false, root)` en `app` | `forms` se procesa **exactamente 1 vez** recibiendo ambos bumps (`dom@v0.1.1` y `layout@v0.2.1`); `dom`, `layout` y `app` NO aparecen como nodos de la cascada. |

### 2.3 Actualizar `tests/own_replaces_test.go`

En `tests/own_replaces_test.go`:
- `TestOwnReplaces_UnpublishedModuleRefusesToTag` (líneas 100-115): con la publicación automática por defecto, si `lib` tiene trabajo sin publicar y `app` corre `Push` con `MockGitClient`, el nuevo comportamiento intenta publicar `lib` automáticamente. Actualizar este test para verificar que `lib` se publica automáticamente y `app` elimina el `replace` y fija la nueva versión de `lib` (renombrar a `TestOwnReplaces_UnpublishedModuleAutoPublishes`).
- `TestOwnReplaces_TestModuleUnpublishedRefusesToTag` (líneas 199-217): actualizar y renombrar a `TestOwnReplaces_TestModuleUnpublishedAutoPublishes` verificando que `lib` se publica y `tests/go.mod` elimina el `replace` y fija la versión publicada conservando `replace github.com/test/app => ..`.
- Conservar intactos `TestOwnReplaces_PublishedModuleIsPinnedAndReplaceDropped`, `TestOwnReplaces_NoTagMeansNoCheck`, `TestOwnReplaces_KeepReplacesPublishesKnowingIt`, `TestOwnReplaces_SelfReferenceIsKept` y `TestOwnReplaces_TestModuleReplaceIsPinned`.

**Commit de etapa 2:** `test: add failing tests for hierarchical replace chain and consolidated cascade`

---

## Etapa 3 — Grafo de `replace` sin publicar y publicación en cadena

**Archivos:**
- `go_replaces_chain.go` (nuevo)
- `go_handler.go` (integrar llamada a `publishReplaceChain` en `Push` y añadir campo `isChainDependency bool` en `Go`)

### 3.1 Constantes y tipos en `go_replaces_chain.go`

```go
package devflow

import (
	"fmt"
	"os"
	"path/filepath"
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
```

### 3.2 `buildUnpublishedReplaceGraph(rootDir string) ([]CascadeNode, error)`

Reglas exactas:
1. Resolver `absRoot, err := filepath.Abs(rootDir)` y leer `rootModPath, _ := modulePathOf(absRoot)`.
2. Helper `directExternalReplaces(repoDir string) ([]ReplaceEntry, error)`:
   - Recorre `append([]string{repoDir}, findSubModuleDirs(repoDir)...)`.
   - En cada directorio usa `gomod := &GoModHandler{}; gomod.SetRootDir(dir); entries, err := gomod.GetReplacePaths()`.
   - Filtra cualquier entrada donde `e.LocalPath == repoDir || strings.HasPrefix(e.LocalPath, repoDir+string(filepath.Separator))` (auto-referencia del mismo repo).
   - Deduplica por `e.ModulePath`.
3. Recorrido recursivo desde `absRoot`:
   - Para cada `e` de `directExternalReplaces(currDir)`:
     - Si `e.LocalPath == absRoot`: ciclo que vuelve a la raíz → retornar `fmt.Errorf("%s: %s -> %s", errReplaceCyclePrefix, currMod, e.ModulePath)`.
     - Verificar que `filepath.Join(e.LocalPath, "go.mod")` exista (`os.Stat`); si no existe → retornar `fmt.Errorf("%s: %s => %s", errReplaceTargetMissing, e.ModulePath, e.LocalPath)`.
     - Llamar a `_, why := publishedTag(e.LocalPath)`.
     - Si `why == ""`: ya está publicado (no entra al grafo; `reconcileOwnReplaces` lo fijará a su tag).
     - Si `why != ""`:
       - Verificar `CodejobPhaseOf(e.LocalPath) == PhaseRunning` → si sí, retornar `fmt.Errorf("%s: %s (%s)", errReplaceActiveSession, e.ModulePath, ErrPushBlockedActiveCodejob)`.
       - Registrar el nodo `CascadeNode{Dir: e.LocalPath, ModulePath: e.ModulePath}` y la arista `currMod` depende de `e.ModulePath` (solo si `currDir != absRoot`, pues `absRoot` no va en `nodes`, siempre se publica al final).
       - Visitar `e.LocalPath` recursivamente con estado `visiting` (gris) / `visited` (negro): si se revisita un nodo gris → retornar `fmt.Errorf("%s: %s -> %s", errReplaceCyclePrefix, currMod, e.ModulePath)`.
4. Si no hay nodos sin publicar, retornar `nil, nil`.
5. Ordenar los nodos con `topologicalSort(nodes)` (de `cascade.go`):
   - En `topologicalSort`, si `B` tiene `DependsOn: ["A"]`, `A` sale antes que `B` (hojas primero → consumidores después).
   - Si `topologicalSort` retorna error, envolver con `errReplaceCyclePrefix`.

### 3.3 `publishReplaceChain` en `go_replaces_chain.go`

Firma:
```go
func (g *Go) publishReplaceChain(message string, skipTests, skipRace, skipVerify bool, searchPath string) ([]publishedModule, error)
```

Pasos exactos:
1. Llamar `nodes, err := buildUnpublishedReplaceGraph(g.rootDir)`. Si `err != nil`, retornar `nil, err`.
2. Si `len(nodes) == 0`, retornar `nil, nil`.
3. Imprimir encabezado compacto de orden:
   ```go
   names := make([]string, 0, len(nodes)+1)
   for _, n := range nodes {
       names = append(names, dependentDisplayName(n.Dir))
   }
   names = append(names, dependentDisplayName(g.rootDir))
   g.consoleOutput("📋 Publish order: " + strings.Join(names, " → "))
   ```
4. Iterar `for i, node := range nodes`:
   - `depName := dependentDisplayName(node.Dir)`
   - Crear `depGit, err := gitmod.NewGit()`, `depGit.SetRootDir(node.Dir)`.
   - Crear `depHandler, err := NewGo(depGit)`, configurar:
     - `depHandler.SetRootDir(node.Dir)`
     - `depHandler.SetBackup(&MockDevBackup{})` (el backup corre una vez al final del `Push` raíz)
     - `depHandler.sumdb = g.sumdb`
     - `depHandler.retryDelay = g.retryDelay`
     - `depHandler.retryAttempts = g.retryAttempts`
     - `depHandler.isChainDependency = true`
     - `var captured strings.Builder`
     - `depHandler.SetConsoleOutput(func(s string) { captured.WriteString(s); captured.WriteByte('\n') })`
   - **Caso tag local ya creado en HEAD pero sin pushear:**
     - Comprobar `hasPending, _ := depGit.HasPendingChanges()` y `existingTag := depHandler.headTag()`.
     - Si `!hasPending && existingTag != ""`:
       - Empujar el tag con `_, err := depGit.PushWithTags(existingTag)`.
       - Si `err != nil`, detener y retornar error formateado con `formatChainStopError(published, depName, err, "", nodes[i+1:], g.rootDir)`.
       - `tag = existingTag`.
     - En caso contrario:
       - Llamar `res, err := depHandler.Push(message, "", skipTests, skipRace, true, true, false, skipVerify, searchPath)`.
       - Si `err != nil`:
         - Guardar log si hubo salida capturada: `logPath := ""`; si `captured.Len() > 0 || err != nil`, escribir `writeGateLog(depName, captured.String()+"\n"+err.Error())`.
         - Imprimir línea compacta de fallo: `g.consoleOutput(fmt.Sprintf("📦 %s → %s ❌ (log: %s)", depName, extractFirstFailure(captured.String()+"\n"+err.Error()), logPath))`.
         - Retornar `published, formatChainStopError(published, depName, err, logPath, nodes[i+1:], g.rootDir)`.
       - `tag = res.Tag`.
   - Esperar disponibilidad de la versión publicada antes de pasar al siguiente consumidor:
     - Si `tag != ""`: llamar `if err := g.WaitForVersionAvailable(node.ModulePath, tag); err != nil { ... detener y reportar ... }`.
   - Añadir a `published = append(published, publishedModule{dir: node.Dir, modulePath: node.ModulePath, tag: tag})`.
   - Imprimir línea compacta de éxito: `g.consoleOutput(fmt.Sprintf("📦 %s → %s ✅", depName, tag))`.
5. Retornar `published, nil`.

### 3.4 Integración en `go_handler.go`

1. Añadir `isChainDependency bool` a `type Go struct`.
2. En `Go.Push`:
   - Justo antes del paso `1.5` (`reconcileOwnReplaces`), cuando `!skipTag && !g.keepReplaces && !g.isChainDependency`:
     ```go
     chainPublished, err := g.publishReplaceChain(message, skipTests, skipRace, skipVerify, searchPath)
     if err != nil {
         return gitmod.PushResult{}, err
     }
     ```
   - Luego corre `g.reconcileOwnReplaces()` normalmente: como todas las dependencias de la cadena ya están publicadas y pusheadas, `reconcileOwnReplaces()` elimina cada `replace`, fija su tag y corre `go mod tidy`.
   - **Nota sobre early exit (línea 311 de `go_handler.go`):** si `!hasPending && g.headTagged()` pero existen `replace` locales en `go.mod` apuntando a módulos sin publicar (`!skipTag && !g.keepReplaces && !g.isChainDependency`), NO hacer early exit `"Nothing to push"` antes de comprobar `buildUnpublishedReplaceGraph`; en cuanto `publishReplaceChain` publique las dependencias y `reconcileOwnReplaces` actualice `go.mod`, el repo raíz tendrá cambios en `go.mod`/`go.sum` y se publicará normalmente.

**Commit de etapa 3:** `feat: auto-publish unpublished local replaces in topological order`

---

## Etapa 4 — Cascada consolidada multi-raíz

**Archivos:**
- `cascade.go`
- `go_handler.go`

### 4.1 Generalizar `cascade.go`

1. Extraer `buildDependentGraphForRoots(rootModules map[string]bool, excludeDirs map[string]bool, searchPath string) ([]CascadeNode, error)`:
   - Reutiliza `modfind.WorkspaceModules(searchPath)` filtrando cualquier módulo cuyo directorio esté en `excludeDirs` (o dentro de alguno de ellos) o cuyo `ModulePath` esté en `rootModules`.
   - Ejecuta la clausura transitiva `collect(m, 0)` partiendo desde cada `m` en `rootModules` (en orden alfabético para determinismo).
   - Aplica `foldChildSubmodules(transitive, moduleToDir)`.
   - Incluye todos los `rootModules` en `inSet` para que cada nodo `CascadeNode.DependsOn` conserve las dependencias hacia cualquier raíz de la ola.
   - Ordena con `topologicalSort(nodes)`.
2. `BuildDependentGraph(rootModule, searchPath string)` delega en `buildDependentGraphForRoots(map[string]bool{rootModule: true}, map[string]bool{absRoot: true}, searchPath)`.
3. Extraer `runCascadeWave(roots map[string]string, excludeDirs map[string]bool, rootCause, searchPath string) CascadeReport`:
   - Llama `buildDependentGraphForRoots(rootSet, excludeDirs, searchPath)`.
   - Pre-carga `publishedVersions` con todos los pares `modPath -> version` de `roots`.
   - El bucle de procesamiento por nodo permanece intacto: cada dependiente externo recibe en `bumps` **todas** las versiones publicadas en la cadena + dependencias intermedias que necesita, en una sola ejecución.
4. `RunCascade(rootModule, rootVersion, rootCause, searchPath string)` delega en `runCascadeWave(map[string]string{rootModule: rootVersion}, map[string]bool{absRoot: true}, rootCause, searchPath)`.

### 4.2 Conectar en `go_handler.go`

En el paso 6 de `Go.Push` (`if !skipDependents && createdTag != ""`):
- Construir `roots := map[string]string{modulePath: createdTag}` y `excludeDirs := map[string]bool{absRoot: true}`.
- Añadir cada elemento `p` de `chainPublished` (`roots[p.modulePath] = p.tag`, `excludeDirs[p.dir] = true`).
- Añadir también los submódulos publicables de la raíz (los que `publishSubmoduleTags` tageó) a `roots`.
- Llamar a `g.runCascadeWave(roots, excludeDirs, message, searchPath)` una sola vez (en lugar de `g.cascade` + `g.cascadeSubmodules` por separado).
- Verificar que todos los tests de `tests/replace_chain_test.go`, `tests/own_replaces_test.go`, `tests/cascade_test.go` y `tests/go_selfdep_test.go` pasen en verde.

**Commit de etapa 4:** `feat: run single consolidated cascade wave for multi-repo replace chain`

---

## Etapa 5 — Documentación y verificación final

**Archivos:**
- `docs/GOPUSH.md` (en inglés): documentar la publicación automática en orden jerárquico de `replace` locales (pre-flight, orden topológico hojas → raíz, reuso del mensaje, tag explícito solo en raíz, salida compacta y cascada consolidada al final).
- `docs/ARCHITECTURE.md` (en inglés): actualizar para cumplir las 4 secciones de arquitectura de `devflow`, mencionando `go_replaces_chain.go` y `runCascadeWave` en `cascade.go`.
- `README.md` (en inglés): actualizar la línea de `gopush` para reflejar la publicación automática por orden de dependencias `replace` y eliminar el bloque obsoleto `## Roadmap` que enlaza a `docs/PLAN.md` (documentación permanente nunca enlaza `docs/PLAN.md`).

**Commit de etapa 5:** `docs: update GOPUSH, ARCHITECTURE and README for replace chain publish`

---

## Tabla de etapas

| Etapa | Foco | Archivos principales |
|---|---|---|
| 1 | Diagrama de flujo y contratos | `docs/diagrams/GOPUSH_FLOW.md` |
| 2 | Tests rojos (TDD) y ajuste de contrato | `tests/replace_chain_test.go`, `tests/own_replaces_test.go` |
| 3 | Grafo de `replace` y publicación en cadena | `go_replaces_chain.go`, `go_handler.go` |
| 4 | Cascada consolidada multi-raíz | `cascade.go`, `go_handler.go` |
| 5 | Documentación y verificación final | `docs/GOPUSH.md`, `docs/ARCHITECTURE.md`, `README.md` |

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
- `grep -rn "TestOwnReplaces_UnpublishedModuleRefusesToTag\|TestOwnReplaces_TestModuleUnpublishedRefusesToTag" tests/` → vacío.
- `grep -rn "docs/PLAN.md" README.md docs/GOPUSH.md docs/ARCHITECTURE.md` → vacío.
- `git diff --stat main` muestra únicamente los archivos previstos en la tabla de etapas.
