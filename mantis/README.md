# Isolated `google/mantis` Security Audit Sandbox

Runs `github.com/google/mantis` inside an isolated, read-only Docker container against a target `webtyp` library or demo-seeded app without exposing the host, SSH keys, keyrings, or production credentials.

## Usage

```bash
mkdir -p mantis/reports
TARGET_REPO=/path/to/repo docker compose -f mantis/compose.yaml run --rm mantis
```

The container mounts `${TARGET_REPO}` at `/workspace:ro` and copies it to `/tmp/audit` (`tmpfs`) before running, so the host working tree is never modified.

## Security Rules

- **Never** mount `$HOME`, `~/.gemini`, `~/.ssh`, `.env`, Docker sockets, or real production data/credentials.
- Provide `GEMINI_API_KEY` only for the active session environment; never write it to disk.
- Treat any finding, output, or suggested patch from Mantis as untrusted until reviewed by a human.

## Closing Confirmed Findings

1. Inspect the confirmed finding in `mantis/reports/`.
2. Write a failing pentest story `S-<AREA>-<NN>` in `webtyp/apptest` (or the app's `tests/pentest_test.go`).
3. Fix the root cause in the owning framework library or module.
4. Verify `gotest -pentest` passes green.
5. Register the story row in `docs/TESTS.md` under `## Pentesting (S-*)`.
