#!/usr/bin/env bash
set -euo pipefail
# Never weaken release gates, even when called from the monitoring workflow.
export SECURITY_MONITOR_ONLY=false
IMAGE="ghcr.io/${GITHUB_REPOSITORY}"
VERSION="$BASE_TAG"
[[ "$BASE_TAG" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]
[[ "$REVISION_TAG" == "$BASE_TAG"-r* ]]
revision_number=${REVISION_TAG#"$BASE_TAG"-r}
[[ "$revision_number" =~ ^[1-9][0-9]*$ ]]
mkdir -p reports
BUILD_DATE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
candidate="${IMAGE}:candidate-${GITHUB_RUN_ID}-${GITHUB_RUN_ATTEMPT}"
docker buildx build --pull --no-cache --platform "linux/amd64" --push \
  --tag "$candidate" --metadata-file "reports/build-amd64.json" \
  --provenance=mode=max --sbom=true \
  --build-arg MOBIUS_VERSION="$VERSION" \
  --build-arg MOBIUS_COMMIT="$COMMIT" \
  --build-arg MOBIUS_BUILD_DATE="$BUILD_DATE" \
  --label "org.opencontainers.image.created=$BUILD_DATE" \
  --label "org.opencontainers.image.revision=$COMMIT" \
  --label "org.opencontainers.image.source=${GITHUB_SERVER_URL}/${GITHUB_REPOSITORY}" \
  --label "org.opencontainers.image.version=$REVISION_TAG" \
  --label "org.opencontainers.image.title=mobius" \
  --label "org.opencontainers.image.licenses=MIT" \
  release-source
digest=$(jq -er '."containerimage.digest"' "reports/build-amd64.json")
ref="${IMAGE}@${digest}"
export DOCKER_DEFAULT_PLATFORM="linux/amd64"
docker pull "$ref"
bash scripts/security/smoke.sh "$ref"
bash scripts/security/scan.sh image "$ref" "reports/amd64" "linux/amd64"
cosign sign --yes "$ref"
# Abort if a new application release appeared during the build.
test "$(gh api "repos/${GITHUB_REPOSITORY}/releases/latest" --jq .tag_name)" = "$BASE_TAG"
# Atomically reserve a fresh revision using a Git ref. Existing refs fail closed.
# Create the ref from the already-published source commit before creating its release.
gh api --method POST "repos/${GITHUB_REPOSITORY}/git/refs" \
  -f "ref=refs/tags/${REVISION_TAG}" -f "sha=$COMMIT"
docker buildx imagetools create --tag "${IMAGE}:${REVISION_TAG}" "$ref"
echo "$ref" > reports/image-digest.txt
python3 scripts/security/refresh.py notes
gh release create "$REVISION_TAG" --verify-tag --latest=false \
  --title "$REVISION_TAG — container security refresh" --notes-file refresh-notes.md
cat refresh-notes.md >> "$GITHUB_STEP_SUMMARY"
