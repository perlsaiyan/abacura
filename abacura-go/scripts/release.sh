#!/usr/bin/env bash
set -euo pipefail

# Abacura Go Release Script
# Usage: ./abacura-go/scripts/release.sh <version> [--dry-run]
# Example: ./abacura-go/scripts/release.sh 1.2.4
#
# Enforces that CHANGELOG.md has a `## [<version>]` section BEFORE tagging,
# uses that section directly as the GitHub Release notes, builds all 4
# CGO_ENABLED=0 platform binaries + abacura-icons.zip + SHA256SUMS.txt,
# and publishes the GitHub Release via `gh`.

if [[ $# -lt 1 ]]; then
  echo "Usage: $0 <version> [--dry-run]" >&2
  echo "Example: $0 1.2.4" >&2
  exit 1
fi

VER="${1#v}"
DRY_RUN=false
if [[ "${2:-}" == "--dry-run" ]]; then
  DRY_RUN=true
fi

if [[ ! "$VER" =~ ^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?$ ]]; then
  echo "ERROR: Invalid semantic version '$VER' (expected X.Y.Z)." >&2
  exit 1
fi

TAG="v${VER}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
GO_DIR="${ROOT}/abacura-go"
VERSION_FILE="${GO_DIR}/internal/version/version.go"
CHANGELOG="${ROOT}/CHANGELOG.md"
REPO="${ABACURA_GH_REPO:-perlsaiyan/abacura}"

cd "$ROOT"

# 1. Require a matching CHANGELOG.md entry (single source of truth for release notes!).
if [[ ! -f "$CHANGELOG" ]] || ! grep -qE "^## \[${VER}\]" "$CHANGELOG"; then
  echo "ERROR: CHANGELOG.md is missing a '## [${VER}] - YYYY-MM-DD' section." >&2
  echo "Add release notes to ${CHANGELOG} first, then re-run $0 ${VER}." >&2
  exit 1
fi

# Extract the exact markdown body of the `## [VER]` section for GitHub Release notes.
NOTES="$(awk -v ver="## [${VER}]" '
  index($0, ver) == 1 { in_sec = 1; next }
  in_sec && /^## \[/ { exit }
  in_sec { print }
' "$CHANGELOG" | sed -e '/./,$!d')"

if [[ -z "${NOTES//[$'\t\r\n ']}" ]]; then
  echo "ERROR: CHANGELOG.md section '## [${VER}]' is empty." >&2
  exit 1
fi

# 2. Ensure the tag does not already exist.
if git rev-parse -q --verify "refs/tags/${TAG}" >/dev/null; then
  echo "ERROR: Git tag ${TAG} already exists." >&2
  exit 1
fi

# 3. Verify `version.go` matches (or update it automatically).
CUR_VER="$(sed -nE 's/^var Version = "([^"]+)"/\1/p' "$VERSION_FILE")"
if [[ "$CUR_VER" != "$VER" ]]; then
  echo "Updating ${VERSION_FILE}: ${CUR_VER} -> ${VER}"
  if [[ "$DRY_RUN" == false ]]; then
    sed -i -E "s/^var Version = \"[^\"]+\"/var Version = \"${VER}\"/" "$VERSION_FILE"
  fi
fi

# 4. Run full Go test suite before tagging or building.
echo "Running Go test suite..."
(cd "$GO_DIR" && go test ./...)

if [[ "$DRY_RUN" == true ]]; then
  echo ""
  echo "=== DRY RUN PASSED for ${TAG} ==="
  echo "Extracted release notes from CHANGELOG.md:"
  echo "$NOTES"
  exit 0
fi

# 5. Commit version bump + CHANGELOG.md if modified, tag, and push.
git add "$VERSION_FILE" "$CHANGELOG"
if ! git diff --cached --quiet; then
  git commit -m "release: ${TAG}"
fi
git tag -a "$TAG" -m "Release ${TAG}"
git push "https://github.com/${REPO}.git" main "$TAG"

# 6. Build all 4 CGO_ENABLED=0 release binaries, icons bundle, and SHA256SUMS.txt.
DIST="$(mktemp -d "${TMPDIR:-/tmp}/abacura-release-${TAG}.XXXXXX")"
trap 'rm -rf "$DIST"' EXIT

echo "Cross-compiling release binaries into ${DIST}..."
(
  cd "$GO_DIR"
  GOOS=linux   GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "${DIST}/abacura-linux-amd64" ./cmd/abacura
  GOOS=darwin  GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "${DIST}/abacura-darwin-amd64" ./cmd/abacura
  GOOS=darwin  GOARCH=arm64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "${DIST}/abacura-darwin-arm64" ./cmd/abacura
  GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -ldflags "-s -w" -o "${DIST}/abacura-windows-amd64.exe" ./cmd/abacura
)

# Refresh local binary (does NOT restart any running daemon).
mkdir -p "${GO_DIR}/bin"
cp "${DIST}/abacura-linux-amd64" "${GO_DIR}/bin/abacura"
chmod +x "${GO_DIR}/bin/abacura"

zip -q -r "${DIST}/abacura-icons.zip" assets/icons assets/linux assets/abacura-banner.png

(
  cd "$DIST"
  sha256sum abacura-linux-amd64 abacura-darwin-amd64 abacura-darwin-arm64 abacura-windows-amd64.exe abacura-icons.zip > SHA256SUMS.txt
  cat SHA256SUMS.txt
)

# 7. Publish GitHub Release using the CHANGELOG.md notes + upgrade footer.
FULL_NOTES="$(printf '%s\n\n### Upgrading\nRun `#update install` inside Abacura (or `abacura update` from your terminal) to upgrade automatically with SHA-256 verification.\n' "$NOTES")"

gh release create "$TAG" \
  --repo "$REPO" \
  --title "Abacura ${TAG}" \
  --notes "$FULL_NOTES" \
  "${DIST}/abacura-linux-amd64" \
  "${DIST}/abacura-darwin-amd64" \
  "${DIST}/abacura-darwin-arm64" \
  "${DIST}/abacura-windows-amd64.exe" \
  "${DIST}/abacura-icons.zip" \
  "${DIST}/SHA256SUMS.txt"

echo "Published Abacura ${TAG} successfully."
