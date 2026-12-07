---
PLAN: "feat!: the browser build tag is gone (D24)"
---

> Read AGENTS.md at the repo root before any change. Moved here when BUILD_DESTINATIONS_MASTER_PLAN closed (2026-12-07).

**BUILD D24, decided:** the `browser` tag no longer exists; the only tag is `wasm` on a Web Worker's `main.go` (D34).
`gotest` fails on a file that carries `browser`, and no tool passes `-tags browser`.

| Site | Change |
|---|---|
| `devflow/buildtag.go:21` (`browserTag`) and its uses in `gotest` | delete the tag; `sides` reports a `//go:build browser` file as an error |
| `sitec/wasm_builder_exec.go:27` (`browserBuildTag`) | stop passing it |
| `goflare/config.go:209` (`browserBuildTag`) | stop passing it and delete the guard that refused it |
| `lang/langc/scan.go:34` (`c.BuildTags = []string{"browser"}`) | delete |
| test files with `//go:build browser`: `pharmacy_manager/tests/ui_test.go`, `supply_manager/tests/ui_test.go`, `chat_room/tests/ui_live_browser_test.go`, `business_calendar/tests/ui_view_wasm_test.go`, `staff_manager/tests/ui_view_test.go`, `room_layout/tests/ui_view_test.go`, `clinical_encounter/tests/conformance_test.go` | a test that needs `syscall/js` moves next to the `frontend/` code it tests (gotest runs `frontend/` in the browser); the rest drops the tag |

Order: the 7 module test files first (each green with the tag removed), then the four tools in one cascade.
