#!/usr/bin/env bash
set -euo pipefail

app_root="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)"
wasm_opt="${app_root}/node_modules/.bin/wasm-opt"
if [[ ! -x "${wasm_opt}" ]]; then
  printf '%s\n' 'Install locked build dependencies first: npm ci --ignore-scripts' >&2
  exit 1
fi
export GOWORK=off
cd "${app_root}/engine"
go_root="$(go env GOROOT)"
runtime_path="${go_root}/lib/wasm/wasm_exec.js"
if [[ ! -f "${runtime_path}" ]]; then
  runtime_path="${go_root}/misc/wasm/wasm_exec.js"
fi
mkdir -p "${app_root}/public"
wasm_raw="$(mktemp "${app_root}/public/.engine-raw.XXXXXX")"
wasm_temp="$(mktemp "${app_root}/public/.engine.XXXXXX")"
trap 'rm -f -- "${wasm_raw}" "${wasm_temp}"' EXIT
GOOS=js GOARCH=wasm go build -mod=readonly -trimpath -ldflags='-s -w' -o "${wasm_raw}" ./cmd/wasm
# Go already emits these instructions. Permit only those existing extensions;
# retain trapping and floating-point semantics during size optimization.
"${wasm_opt}" "${wasm_raw}" -Oz --enable-bulk-memory-opt --enable-nontrapping-float-to-int -o "${wasm_temp}"
cp -- "${runtime_path}" "${app_root}/public/wasm_exec.js"
mv -- "${wasm_temp}" "${app_root}/public/engine.wasm"
