---
PLAN: "fix: gotest's dev pass leaves frontend/ out, like the native passes"
EXECUTOR: local
REVIEWER: none
---

> Read AGENTS.md at the repo root before any change.
> **Local execution:** when the delivery check passes, mark it 🟢 local in the F2b row of
> `veltylabs/mjosefa-cms/docs/OFFLINE_FIRST_MASTER_PLAN.md` and stop. Never push, tag or publish (skill `master-plan`
> «Local execution»). `devflow` has local work of other waves (`console_filter.go`, `gotest_testsindex.go`…): keep it.

# devflow — the dev pass follows the sides

## Why

`gotest`'s native passes never build `frontend/` (`nativePackages`, BUILD_DESTINATIONS D26): it only builds for
js/wasm and the browser pass checks it. The dev pass (`runDevPass`, `buildtag.go`) still runs
`go test -tags dev ./...`, so a module with a `//go:build dev` file and a `frontend/` package that imports
`syscall/js` fails natively. The hole it opens: the executor of `auth/docs/PLAN_DELIVERY_PERMIT.md` added
`//go:build wasm` to `auth/devicepermit/frontend` to get past it, a tag the sides rule forbids. Close the hole, then
the tag goes.

## Tools

```bash
export PATH="$PATH:$(go env GOPATH)/bin"
```

## Stage 1 — the fix (apply exactly)

`buildtag.go`, `runDevPass`, the loop becomes:

```go
	for _, dir := range dirs {
		pkgs, _ := nativePackages(dir, false) // frontend/ only builds for js/wasm: the browser pass checks it
		if len(pkgs) == 0 {
			continue
		}
		args := append([]string{"test", "-tags", devTag, "-count=1", timeoutFlag}, pkgs...)
		cmd := GoTestCmdFn(context.Background(), dir, "go", args...)
		cmd.Stdout = &out
		cmd.Stderr = &out
		if err := cmd.Run(); err != nil {
			failed = true
		}
	}
```

The doc comment of `runDevPass` gains one sentence: «Like the native passes it never builds `frontend/`.»

## Stage 2 — test

`tests/gotest_devtag_test.go`, a new subtest at the end of `TestGo_DevTaggedFilesGetADevPass`:

```go
	t.Run("DevPassLeavesFrontendOut", func(t *testing.T) {
		dir, cleanup := testCreateGoModule("example.com/devfront")
		defer cleanup()
		os.WriteFile(filepath.Join(dir, "debug_dev.go"), []byte("//go:build dev\n\npackage main\n"), 0644)
		os.MkdirAll(filepath.Join(dir, "frontend"), 0755)
		os.WriteFile(filepath.Join(dir, "frontend", "page.go"), []byte("package frontend\n\nimport \"syscall/js\"\n\nvar _ = js.Global\n"), 0644)

		any := captureGoTest(t, dir, devflow.TestOptions{NoCache: true})
		if !any(hasDevTag) {
			t.Fatal("a module with //go:build dev files must still get a dev pass")
		}
		reachesFrontend := func(a []string) bool {
			for _, s := range a {
				if s == "./..." || strings.HasSuffix(s, "/frontend") {
					return true
				}
			}
			return false
		}
		if any(func(a []string) bool { return hasDevTag(a) && reachesFrontend(a) }) {
			t.Error("the dev pass builds frontend/, which only builds for js/wasm")
		}
	})
```

Imports gain `"strings"`.

## Stage 3 — documentation

`docs/GOTEST.md` line 123, the **dev tests** row: the command column becomes
`go test -tags dev <the native packages>` and gains «(never `frontend/`: the browser pass checks it)».

## Delivery check

```bash
gotest                                     # in devflow/ ✅
go install ./cmd/gotest
cd ../auth && F="devicepermit/frontend/frontend.go devicepermit/frontend/frontend_test.go tests/devicepermit_test.go" \
  && sed -i '1{/^\/\/go:build !\{0,1\}wasm$/d}' $F && sed -i '1{/^$/d}' $F \
  && gotest                                # in auth/ ✅, «dev tests» included, with no tag in devicepermit/frontend
```
