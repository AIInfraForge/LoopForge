#!/usr/bin/env bash
# Build the standalone, fixed-command Feishu helper, without app credentials.
set -euo pipefail
umask 022
repo=$(cd "$(dirname "$0")/.." && pwd)
usage() {
  echo "usage: [GOOS=… GOARCH=…] $0 native OUTPUT_DIRECTORY | $0 docker" >&2
  exit 2
}
mode=${1:-}
case "$mode:$#" in
  native:2)
    target_os=$(go env GOOS)
    mkdir -p -- "$2"
    output=$(cd "$2" && pwd)
    ;;
  docker:1)
    target_os=linux
    output=$(mktemp -d)
    trap 'rm -rf -- "$output"' EXIT
    ;;
  *) usage ;;
esac
target_arch=$(go env GOARCH)
case "$target_os" in linux|darwin|windows) ;; *) usage ;; esac
case "$target_arch" in amd64|arm64) ;; *) usage ;; esac
binary="$output/lark-cli"
if [[ $target_os == windows ]]; then binary="$binary.exe"; fi
if [[ -e "$binary" || -L "$binary" ]]; then
  echo "Refusing to overwrite $binary. Choose an empty output directory." >&2
  exit 1
fi
cd "$repo"
GOOS="$target_os" GOARCH="$target_arch" CGO_ENABLED=0 \
  go build -mod=readonly -buildvcs=false -trimpath -ldflags="-s -w" -o "$binary" ./cmd/loopforge-lark-cli
chmod 0555 "$binary"
if [[ $mode == docker ]]; then
  # Stage only this helper. Never send the repository to the Docker daemon.
  cp deploy/feishu-cli.Dockerfile "$output/Dockerfile"
  docker build --network=none --platform "linux/$target_arch" --iidfile "$output/image.id" "$output" >&2
  image=$(cat "$output/image.id")
  [[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]]
  # Resolve to the exact locally loaded image ID for --pull=never.
  image=$(docker image inspect --format '{{.Id}}' "$image")
  [[ "$image" =~ ^sha256:[0-9a-f]{64}$ ]]
  echo "LOOPFORGE_LARK_DOCKER_IMAGE=$image"
elif [[ $target_os == windows ]]; then
  echo "$binary must be signed before installing. Pin its SHA-256 after signing." >&2
else
  if command -v sha256sum >/dev/null; then
    digest=$(sha256sum < "$binary")
  else
    digest=$(shasum -a 256 < "$binary")
  fi
  printf 'LOOPFORGE_LARK_CLI_PATH=%s\nLOOPFORGE_LARK_CLI_SHA256=%s\n' "$binary" "$(echo "$digest" | cut -d' ' -f1)"
fi
