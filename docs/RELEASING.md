# Releasing Abacura

Every Abacura release MUST update `CHANGELOG.md` and `abacura-go/internal/version/version.go` before tagging and publishing.

## Release Checklist

1. **Update [`CHANGELOG.md`](../CHANGELOG.md)**
   - Add a new top section formatted as:
     ```markdown
     ## [X.Y.Z] - YYYY-MM-DD

     ### Added / Changed / Fixed
     - ...
     ```
   - `CHANGELOG.md` is the single source of truth for both GitHub Release notes and external announcements (e.g., Slack release posts).

2. **Dry-run the release script**
   ```bash
   ./abacura-go/scripts/release.sh X.Y.Z --dry-run
   ```
   This verifies the `## [X.Y.Z]` changelog section exists and is non-empty, confirms the tag doesn't already exist, and runs `go test ./...`.

3. **Cut and publish the release**
   ```bash
   ./abacura-go/scripts/release.sh X.Y.Z
   ```
   The script automatically:
   - Bumps `abacura-go/internal/version/version.go` (`var Version = "X.Y.Z"`)
   - Runs `go test ./...`
   - Commits `version.go` + `CHANGELOG.md`, creates annotated tag `vX.Y.Z`, and pushes `main` and `vX.Y.Z`
   - Cross-compiles all 4 `CGO_ENABLED=0` binaries (`abacura-linux-amd64`, `abacura-darwin-amd64`, `abacura-darwin-arm64`, `abacura-windows-amd64.exe`), builds `abacura-icons.zip`, and generates `SHA256SUMS.txt`
   - Publishes the GitHub Release via `gh release create` using the `CHANGELOG.md` section as the release body
   - Refreshes the local `abacura-go/bin/abacura` binary (without restarting any running daemon)

> **Important:** Asset names (`abacura-<os>-<arch>[.exe]` and `SHA256SUMS.txt`) are required by the built-in self-updater (`#update install` / `abacura update`). Always use `abacura-go/scripts/release.sh` so asset naming and checksums stay consistent.
