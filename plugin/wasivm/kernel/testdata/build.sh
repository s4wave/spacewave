#!/usr/bin/env bash
# Builds threads.wasm and threads-plain.wasm from threads.c. It needs zig,
# for its clang and wasm linker, and Binaryen's wasm-opt, whose Asyncify pass
# lets the kernel unwind and rewind the guest. threads-plain.wasm is the same
# guest without that pass, which the kernel cannot switch threads in.
set -euo pipefail
cd "$(dirname "$0")"

zig cc -target wasm32-freestanding -O1 -g -nostdlib \
  -Wl,--no-entry -Wl,--export=_start -Wl,--export-table \
  -o threads.unopt.wasm threads.c
wasm-opt -O1 -g --strip-dwarf --asyncify threads.unopt.wasm -o threads.wasm
wasm-opt -O1 -g --strip-dwarf threads.unopt.wasm -o threads-plain.wasm
rm threads.unopt.wasm
