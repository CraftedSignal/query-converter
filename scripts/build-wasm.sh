#!/usr/bin/env bash
set -euo pipefail

app_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
export GOWORK=off
go_root="$(go env GOROOT)"
runtime_path="${go_root}/lib/wasm/wasm_exec.js"
if [[ ! -f "${runtime_path}" ]]; then
  runtime_path="${go_root}/misc/wasm/wasm_exec.js"
fi
mkdir -p "${app_root}/public"
wasm_temp="$(mktemp "${app_root}/public/.engine.XXXXXX")"
trap 'rm -f -- "${wasm_temp}"' EXIT
cd "${app_root}/engine"
GOOS=js GOARCH=wasm go build -mod=readonly -trimpath -ldflags='-s -w' -o "${wasm_temp}" ./cmd/wasm
cp -- "${runtime_path}" "${app_root}/public/wasm_exec.js"
mv -- "${wasm_temp}" "${app_root}/public/engine.wasm"
