#!/bin/bash
# iPXE wraps the linked ELF in a compressed ROM. Check it before packaging.
set -euo pipefail
export LC_ALL=C
for loader in "${@:?expected a BIOS loader}"; do
  test -s "$loader"
  header=$(readelf -h "$loader.tmp")
  if ! grep -Eq 'Class: +ELF32$' <<<"$header" || ! grep -Eq 'Machine: +Intel 80386$' <<<"$header"; then
    echo "Expected an i386 BIOS loader in $loader.tmp" >&2
    exit 1
  fi
  symbols=$(nm "$loader.tmp")
  for symbol in memsize_setting colour_exec cpair_exec; do
    grep -q " $symbol$" <<<"$symbols" || { echo "$loader is missing $symbol" >&2; exit 1; }
  done
done
