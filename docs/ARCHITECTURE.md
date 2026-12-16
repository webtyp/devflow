# Architecture — `webtyp/devflow`

`devflow` provides the developer CLIs (`gotest`, `gopush`, `gonew`, `codejob`, `goinstall`) with thin `cmd/*/main.go` entrypoints and all logic in the library package.

## `gotest -pentest`

- `gotest_pentest.go` implements `hasPentestTests`, `runPentestTests` (`go test -v -tags=pentest -count=1 ./tests/`), and `runGovulncheck` (`govulncheck ./...`), both routed through `GoTestCmdFn` for deterministic testing.
- `gotest_testsindex.go` (`CheckTestsIndex`) validates `docs/TESTS.md`, including `//go:build pentest` tests and the `## Pentesting (S-*)` section.
