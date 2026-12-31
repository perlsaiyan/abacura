# Abacura Repository Guidelines

## Architecture & Scope
- **Main codebase:** Pure-Go TUI MUD client in `abacura-go/` (`CGO_ENABLED=0`, zero runtime dependencies).
- **Single version source of truth:** `abacura-go/internal/version/version.go` (`var Version = "X.Y.Z"`).
- **Personal automation scripts:** Do NOT commit personal/character-specific Lua scripts into this public repository; keep generic examples in `abacura-go/scripts/` only.
- **Legacy Python client:** Archived at git tag `legacy-python` (`66f93e5`); do not re-introduce Python code to `main`.

## Release Process (Required)
Whenever cutting a new release (`vX.Y.Z`):
1. **Always update `CHANGELOG.md` FIRST** with a `## [X.Y.Z] - YYYY-MM-DD` section documenting all user-facing changes (this is consumed by GitHub Releases and external release announcements).
2. **Use `./abacura-go/scripts/release.sh X.Y.Z`** (see `docs/RELEASING.md`):
   - Enforces that `CHANGELOG.md` contains `## [X.Y.Z]` before tagging.
   - Bumps `abacura-go/internal/version/version.go`, runs `go test ./...`, commits `version.go` + `CHANGELOG.md`, tags `vX.Y.Z`, and pushes `main` + `vX.Y.Z`.
   - Builds all 4 `CGO_ENABLED=0` binaries (`linux/amd64`, `darwin/amd64`, `darwin/arm64`, `windows/amd64`), `abacura-icons.zip`, and `SHA256SUMS.txt` (required by `#update install`).
   - Publishes the GitHub Release using the extracted `CHANGELOG.md` section as the release notes.

## Testing & Verification
- Run `cd abacura-go && go test ./...` before every commit.
- Verify `CGO_ENABLED=0` cross-compilation when adding dependencies or platform-specific code.
