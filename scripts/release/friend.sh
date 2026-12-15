#!/usr/bin/env bash
# Package a clean checkout after npm run build in web/. No network publishing.
set -euo pipefail
cd "$(dirname "$0")/../.."
tag=${1:?usage: friend.sh vX.Y.Z output-directory [notes]}
[[ "$tag" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Expected stable tag vX.Y.Z" >&2; exit 1; }
version=${tag#v}
commit=$(git rev-parse HEAD)
build=$(date -u +%Y%m%d%H%M)
feed=https://github.com/ffffhx/persona/releases/latest/download
[[ -f web/dist/index.html && -f web/dist/public-share/index.html ]] || { echo "Build web/ first" >&2; exit 1; }
[[ -z "$(git status --porcelain -- server sdk integrations web scripts/deploy)" ]] || { echo "Commit source changes before packaging" >&2; exit 1; }
mkdir "${2:?provide a new output directory}"
out=$(cd "$2" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT
# Isolate generated files from the developer's workspace.
git archive "$commit" server sdk integrations | tar -x -C "$work"
cp -R web/dist/. "$work/server/internal/hub/webdist/"
python3 scripts/persona_identity.py --render-installer scripts/deploy/install.sh "$out/install.sh" "$feed"
cp scripts/deploy/install-windows.ps1 "$out/"
printf '%s\n' "$version" > "$out/VERSION"
flags="-s -w -X main.version=$version -X main.channel=release -X main.build=$build -X main.commit=$commit -X main.updateURL=$feed"
(
  cd "$work/server"
  go mod verify
  go generate ./internal/runtimepkg
  go run ./internal/webasset/precompress internal/hub/webdist
  tags=$(cat build-tags.txt)
  for target in linux/amd64 darwin/arm64 windows/amd64; do
    programs=(personad persona-node persona-link)
    if [[ $target != windows/* ]]; then programs+=(persona-hub persona-manager); fi
    for program in "${programs[@]}"; do
      name=$program-${target%/*}-${target#*/}
      echo "Building $name"
      CGO_ENABLED=0 GOOS=${target%/*} GOARCH=${target#*/} go build -trimpath -tags "$tags" -ldflags "$flags" -o "$work/$name" "./cmd/$program"
      gzip -n -6 -c "$work/$name" > "$out/$name.gz"
    done
  done
  go run ./internal/runtimepkg/check "$work"/personad-* "$work"/persona-node-*
  go build -trimpath -tags "$tags" -o "$work/publisher" ./cmd/personad
)
"$work/publisher" release manifest --dir "$out" --version "$version" --build "$build" --commit "$commit" \
  --notes "${3:-$(git log -1 --format=%s)}" --out "$out/latest.json"
"$work/publisher" release verify --dir "$out"
(
  cd "$out"
  shasum -a 256 *.gz VERSION install.sh install-windows.ps1 latest.json > SHA256SUMS
  shasum -a 256 -c SHA256SUMS
)
