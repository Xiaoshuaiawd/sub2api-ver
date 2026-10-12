#!/usr/bin/env bash
set -euo pipefail

backend_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
target_os="${GOOS:-$(go env GOOS)}"
target_arch="${GOARCH:-$(go env GOARCH)}"
output_path="${OUTPUT:-${backend_dir}/dist/intelligent-apikey-${target_os}-${target_arch}.s2plugin}"
temporary_dir="$(mktemp -d)"
trap 'rm -rf "${temporary_dir}"' EXIT

cd "${backend_dir}"
GOOS="${target_os}" GOARCH="${target_arch}" go build -trimpath -o "${temporary_dir}/apikey-scheduler-plugin" ./cmd/apikey-scheduler-plugin

arguments=(
  -binary "${temporary_dir}/apikey-scheduler-plugin"
  -ui-dir examples/apikey-scheduler-plugin/ui
  -goos "${target_os}"
  -goarch "${target_arch}"
  -requires "${REQUIRES:-">=0.1.179 <0.2.0"}"
  -out "${output_path}"
)
if [[ -n "${SIGNING_KEY:-}" || -n "${KEY_ID:-}" ]]; then
  arguments+=(-signing-key "${SIGNING_KEY:-}" -key-id "${KEY_ID:-}")
fi

go run ./cmd/apikey-scheduler-pack "${arguments[@]}"
printf '已构建插件包：%s\n' "${output_path}"
