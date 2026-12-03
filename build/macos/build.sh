#!/usr/bin/env bash
set -euo pipefail

script_dir="$(CDPATH='' cd -- "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

IFS= read -r -p 'Go executable or installation directory (Enter: use PATH): ' go_path || exit 1
if [[ -z "$go_path" ]]; then
    if ! go_path="$(type -P go)"; then
        printf '%s\n' 'Go was not found in PATH. You must enter its location.' >&2
        IFS= read -r -p 'Go location: ' go_path || exit 1
    fi
fi
if [[ -d "$go_path" ]]; then
    if [[ -x "$go_path/bin/go" ]]; then
        go_path="$go_path/bin/go"
    else
        go_path="$go_path/go"
    fi
fi
if [[ ! -f "$go_path" || ! -x "$go_path" ]]; then
    printf '%s\n' 'Enter a valid path to go or its installation directory.' >&2
    exit 1
fi
[[ "$go_path" == /* ]] || go_path="$PWD/$go_path"

IFS= read -r -p 'Output directory (Enter: script directory): ' output_dir || exit 1
output_dir="${output_dir:-$script_dir}"
[[ "$output_dir" == /* ]] || output_dir="$PWD/$output_dir"
mkdir -p "$output_dir"
binary="$output_dir/codex-retry-proxy"

cd -- "$script_dir/../.."
CGO_ENABLED=0 GOOS=darwin "$go_path" build -trimpath -o "$binary" .
printf 'Built %s\n' "$binary"
