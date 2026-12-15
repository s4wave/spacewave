#!/usr/bin/env bash
# Builds threads.wasm from threads.c. It needs zig, for its clang and wasm
# linker, and Binaryen's wasm-opt, whose Asyncify pass lets the kernel unwind
# and rewind the guest.
set -euo pipefail
cd "$(dirname "$0")"

zig cc -target wasm32-freestanding -O1 -g -nostdlib \
  -Wl,--no-entry -Wl,--export=_start -Wl,--export-table \
  -o threads.unopt.wasm threads.c
wasm-opt -O1 -g --strip-dwarf --asyncify threads.unopt.wasm -o threads.wasm
rm threads.unopt.wasm
