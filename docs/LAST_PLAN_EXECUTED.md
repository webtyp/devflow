---
PLAN: "fix(gopush): una sola cascada, transitiva y en orden; el require se fija al quitar el replace (GOPUSH_CASCADE D1, D2)"
EXECUTOR: local
REVIEWER: none
---

> Lee `AGENTS.md` en la raíz del repo antes de cualquier cambio.
> **Termina solo:** cuando la verificación de entrega pase, deja el árbol listo; no preguntes si seguir.

# Plan — la cascada de `gopush` llega a todos y no se traba con un `require` falso

Master: `webtyp/docs/GOPUSH_CASCADE_MASTER_PLAN.md` (D1, D2). Skill: **bug-fix-flow** (prueba que falla primero).

## Los dos defectos (comprobados 2026-12-15)

1. **No llega al segundo nivel.** `Push` (paso 6, `go_handler.go` ~480) y `CascadeHead` (`go_handler.go` ~266) llaman a
   `UpdateDependents` (`go_mod.go:676`): solo dependientes **directos**, en paralelo. Cada uno se publica con
   `depHandler.Push(commitMsg, "", true, true, true, …)` (`go_handler.go` ~753), cuyo quinto argumento apaga su cascada:
   los dependientes del dependiente nunca suben (2026-12-15: `appkit` → `appkitc` publicado, `app` quedó atrás, dos veces).
   La cascada transitiva y ordenada ya existe y tiene pruebas — `BuildDependentGraph` + `RunCascade` (`cascade.go:57,216`,
   `tests/cascade_test.go`) — pero nada fuera de las pruebas la llama.
2. **Se traba con un `require` falso.** `UpdateDependentModule` (`go_handler.go` ~633) quita el `replace` con
   `RemoveReplace` y luego corre `go get <mod>@<tag>`. Si el `require` dice `v0.0.0-00010101000000-000000000000`
   (lo que deja un `replace` hacia un módulo sin publicar), Go no carga el grafo y `go get` falla:
   `invalid version: unknown revision 000000000000` (8 dependientes de `layout` v0.3.184). `go_replaces.go:64` ya lo
   resuelve bien con `go mod edit -dropreplace=<mod> -require=<mod>@<tag>`.

**Huecos (bug-fix-flow paso 2):** dos caminos para una misma intención (cascada directa y transitiva), y el correcto estaba
desconectado; dos funciones que fijan una versión tras quitar un `replace`, una de ellas mal. Se cierran dejando **un**
camino y **una** función.

## Etapa 0 — línea base

`gotest` en `webtyp/devflow` → anotar el resultado. Árbol limpio esperado (v0.4.248).

## Etapa 1 — las pruebas que fallan primero

1. **`tests/cascade_test.go`, nueva `TestCascadeHeadReachesTheDependentOfADependent`.**
   - Armar el repo como `TestPush_MissingSubmoduleTagOnTaggedHeadPublishesIt` (`tests/go_selfdep_test.go`):
     `ws, repoDir, _ := setupSubmoduleRepo(t)`, `git add .`, `commit`, `tag v0.0.1`, `push -u origin main v0.0.1`.
     `t.Setenv("GOPROXY", "off")`.
   - En `ws` crear dos módulos sin git: `ws/b/go.mod` = `module github.com/test/b` + `require github.com/test/mod v0.0.0`,
     y `ws/c/go.mod` = `module github.com/test/c` + `require github.com/test/b v0.0.0` (el módulo del repo de
     `setupSubmoduleRepo` es `github.com/test/mod`; confirmarlo leyendo esa función).
   - `g.SetCascadeProcessFn(fake)` y `t.Cleanup(func() { g.SetCascadeProcessFn(nil) })`. El `fake` guarda `(node.ModulePath, bumps)`
     y responde `CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.5.0"}` para `github.com/test/b`, y
     `CascadeOutcome{Status: devflow.CascadeStatusPublished, Version: "v0.0.1"}` para cualquier otro.
   - `defer testChdir(t, repoDir)()`, crear el handler como en esa prueba, y llamar `gh.CascadeHead(ws)`.
   - Exigir: `github.com/test/c` fue procesado y sus `bumps` contienen `{ModulePath: "github.com/test/b", NewVersion: "v0.5.0"}`;
     `github.com/test/b` fue procesado **antes** que `github.com/test/c`.
   - Hoy falla: `CascadeHead` no pasa por el procesador.
2. **`tests/depsonly_test.go`, nueva `TestCascadePinsTheRequireWhenItDropsTheReplace`.** Copiar el armado de
   `TestDepsOnly_UncommittedGoModGetsTheBumpWithoutACommit` (repo git en `depDir`, `go.mod` sin commit → resultado
   `CascadeStatusLocal`, sin puerta), con este `go.mod` sin commit:
   ```
   module github.com/test/myapp

   go 1.20

   require github.com/test/mylib v0.0.0-00010101000000-000000000000

   replace github.com/test/mylib => ../mylib
   ```
   - En el `command.Exec` falso: `go mod edit …` corre el `go` real (`return orig(name, args...)`); `go get …` responde
     `exec.Command("bash", "-c", "! grep -q 'v0.0.0-00010101000000-000000000000' go.mod")` (como Go real: falla mientras el
     `require` falso siga ahí); `go mod tidy` → `exec.Command("true")`; `go version` y `gotest` como en la prueba copiada.
   - `g.UpdateDependentModule(depDir, []gitmod.DepBump{{ModulePath: "github.com/test/mylib", NewVersion: "v0.3.0"}}, "")`.
   - Exigir: sin error, `outcome.Status == devflow.CascadeStatusLocal`, y el `go.mod` final contiene
     `github.com/test/mylib v0.3.0` y no contiene `replace github.com/test/mylib`.
   - Hoy falla: `go get failed after retries`.

`go test ./tests/ -run 'TestCascadeHeadReachesTheDependentOfADependent|TestCascadePinsTheRequireWhenItDropsTheReplace'`
→ las dos fallan por la razón dicha. Si alguna falla por otra razón (armado), corregir el armado, no el código.

## Etapa 2 — una sola función que fija la versión (D1)

1. `go_replaces.go`: extraer de la línea ~64 una función sin exportar
   `func pinRequire(dir, module, version string) error` que corre
   `command.RunInDir(dir, "go", "mod", "edit", "-dropreplace="+module, "-require="+module+"@"+version)`; el bucle de `pins`
   la llama (mismo mensaje de error que hoy).
2. `go_handler.go` `UpdateDependentModule`: en los dos bucles de `go get` (submódulos ~670 y raíz ~678), antes de cada
   `command.RunWithRetry(..., "go", []string{"get", target}, ...)`, llamar `pinRequire(<dir del bucle>, bump.ModulePath, bump.NewVersion)`;
   si falla, `return g.reportFail(depName, err)`. En los submódulos, solo para los que tenían el `replace`
   (los `h.Modified` del bucle actual) y que requieren el módulo (`h` lo nombra en su `go.mod`); en la raíz, para cada `bump`.

## Etapa 3 — una sola cascada: transitiva y en orden (D2)

1. `cascade.go` `findAllModules`: excluir también todo módulo **dentro** del repo que se publica (no solo la raíz), con la misma
   regla que hoy usa `FindDependentModules` (`go_mod.go` ~730: prefijo `absRoot + separador`). Sus submódulos (`tests/`,
   `stories/`) los prepara `syncInternalSubmodules` antes del commit; nunca son nodos de la cascada.
2. `cascade.go` `defaultCascadeProcessor`: antes de `UpdateDependentModule`, por cada `bump`
   `if err := g.WaitForVersionAvailable(b.ModulePath, b.NewVersion); err != nil { return CascadeOutcome{}, err }`.
   La espera pasa de «una vez para la raíz» a «antes de usar cada versión», que cubre también las publicadas dentro de la ola.
   Hoy una espera fallida terminaba la cascada en silencio (`return nil` tras imprimir `⏳`); ahora es un fallo del nodo,
   que `RunCascade` anota en el registro de fallos (`cascade_failures.json`) y se ve al final de `gopush`.
3. `RunCascade`: primera línea de salida `g.consoleOutput(fmt.Sprintf("🚀 Cascade: %d modules in dependency order", len(nodes)))`
   (reemplaza a la de `UpdateDependents`). Sin otros cambios: ya pasa a cada nodo las versiones publicadas antes en la ola.
4. Nueva función sin exportar en `cascade.go`:
   ```go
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
   ```
   (El único error que se devuelve es el del grafo; los fallos de cada nodo ya quedan en el reporte y en el registro.)
5. Llamadores: `go_handler.go` `CascadeHead` (~266), `Push` paso 6 (~480) y `go_selfdep.go` `cascadeSubmodules` (~163) cambian
   `g.UpdateDependents(...)` por `g.cascade(...)` con los mismos argumentos.
6. Borrar `UpdateDependents` y `FindDependentModules` (`go_mod.go` ~675–760). Pruebas que los usan:
   - `tests/coverage_test.go` `TestGoUpdateDependentsNoSearchPath`: borrarla (la cubre `BuildDependentGraph`).
   - `tests/go_selfdep_test.go` ~53: la comprobación «excluye submódulos internos» pasa a `gh.BuildDependentGraph("github.com/parent", tmpDir)`:
     ningún nodo con `Dir` dentro del repo. Actualizar el comentario de ~189 (`cascadeSubmodules` ya no llama `UpdateDependents`).
7. No tocar `UpdateDependentModule` más allá de la etapa 2: sigue publicando cada dependiente con su cascada apagada
   (quinto argumento `true`), porque ahora la ola completa la lleva `RunCascade`.

## Etapa 4 — documentación

- `docs/GOPUSH.md`, pasos 7–8: «For each dependent (in parallel)» → «Every module that depends on it, directly or through another
  dependent, in dependency order: a dependent published in the cascade passes its new version to its own dependents». En la viñeta
  de `replace`: «Removes the replace … and pins the require to the published version (`go mod edit -dropreplace -require`) before
  `go get`». La espera por la versión: «waits for each version before using it; a version that never appears is a failure of that
  dependent, recorded in the ledger».
- `docs/diagrams/`: si algún diagrama muestra la cascada en paralelo, actualizarlo (buscar `parallel`).

## Verificación de entrega

- Las dos pruebas de la etapa 1 pasan; `tests/cascade_test.go` completo pasa.
- `gotest` en `webtyp/devflow` ✅.
- `grep -rn "UpdateDependents\|FindDependentModules" --include=*.go .` → vacío.
- `go install ./cmd/gopush` (para probarlo en local; la publicación la hace F2 del master).
- Al terminar: `mv docs/PLAN_CASCADE.md docs/LAST_PLAN_EXECUTED.md` y marcar F1 en el master.
