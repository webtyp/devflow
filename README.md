# DevFlow
<img src="docs/img/badges.svg">
<img src="docs/img/badges.svg">

Complete Go development automation: project init, testing, versioning, updates, and backups. Single-line output optimized for AI agents and terminals.

## Commands

- **[gonew](docs/GONEW.md)** - Initialize new Go projects
- **[gotest](docs/GOTEST.md)** - Run tests, vet, style checks, race detection, coverage, badges, and security pentest gate (`gotest -pentest`, `-skip-race`, `-no-badges`)
- **[gopush](docs/GOPUSH.md)** - Automated publish workflow: publishes all unpublished workspace repos in parallel topological levels (`webtyp/device`) with a single consolidated cascade (or scoped to the current repo with `--no-cascade` / `[tag]`), using `GOPROXY=direct` and fast cascade gates (`-skip-race -no-badges`).
- **[devbackup](docs/DEVBACKUP.md)** - Configure and execute automated backups
- **[badges](docs/BADGES.md)** - Generate SVG badges for README (test status, coverage, etc.)
- **[goinstall](docs/GOINSTALL.md)** - Install all devflow commands at once
- **[codejob](docs/CODEJOB.md)** - Send coding tasks to AI agents using explicit commands (Jules, etc.); `codejob pull` lists every PR commit and `codejob close` refuses commits nobody reviewed

## Configuration

- **[GitHub Auth](docs/GITHUB.md)** - Configure GitHub authentication (OAuth, tokens, multi-account)

## Installation

```bash
# Install all commands at once (includes codejob and all other tools)
go install webtyp.com/devflow/cmd/goinstall@latest && goinstall
```

Or install a single command — see each tool's doc linked above.

## Features

- **Transactional CodeJob** - Branch switching is atomic; state (PLAN.md, .env) is only mutated after a verified checkout.
- **Intelligent push** - Auto-pulls with `--rebase` on non-fast-forward rejection
- **Zero config** - Auto-detects tests, project structure, WASM environments
- **Minimal output** - Single-line summaries for terminals and LLMs
- **Smart versioning** - Auto-increments tags, skips duplicates
- **Multi-account** - Switch GitHub orgs easily (cdvelop, veltylabs, webtyp)
- **Dependency updates** - Auto-updates dependent modules in workspace
- **Full testing** - Combines vet, style checks (staticcheck SA, S and QF), tests, race detection, **exact weighted coverage** across all packages, and **[docs/TESTS.md index check](docs/GOTEST.md)**.

## License

MIT
