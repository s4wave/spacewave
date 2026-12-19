#!/usr/bin/env bash
set -euo pipefail

# Build a static spacewave-kconfig-eval helper binary from the unique
# ./os/cmd/spacewave-kconfig-eval package into a non-colliding output path,
# and optionally assemble and smoke-check a dedicated trusted Linux Kconfig
# tool root outside $HOME (never host / or user home).

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd "$SCRIPT_DIR/../../.." && pwd)"

OUT_BIN=""
UNIQUE_DIR=0
TARGET_GOOS=""
TARGET_GOARCH=""
TOOLROOT_DIR=""
BUILDROOT_HOST_DIR=""
PRINT_ENV=0

usage() {
  cat <<'EOF'
Usage: package-helper.sh [options]

Options:
  --out <path>              Output path for the static spacewave-kconfig-eval binary.
  --unique-dir              Allocate a unique temp directory outside $HOME for the binary.
  --goos <os>               Target GOOS (default: go env GOOS).
  --goarch <arch>           Target GOARCH (default: go env GOARCH).
  --prepare-toolroot <dir>  Linux only: assemble a dedicated trusted Kconfig tool root at <dir>
                            and verify `make --version` inside Bubblewrap.
  --buildroot-host <dir>    Optional trusted Buildroot host/ cross-toolchain sysroot to validate
                            and emit as SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR with --print-env.
  --print-env               Print SPACEWAVE_KCONFIG_HELPER_BIN (and TOOL_ROOT / BUILDROOT_HOST_DIR).
  -h, --help                Show this help.
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --out)
      OUT_BIN="${2:?--out requires a path}"
      shift 2
      ;;
    --unique-dir)
      UNIQUE_DIR=1
      shift
      ;;
    --goos)
      TARGET_GOOS="${2:?--goos requires a value}"
      shift 2
      ;;
    --goarch)
      TARGET_GOARCH="${2:?--goarch requires a value}"
      shift 2
      ;;
    --prepare-toolroot)
      TOOLROOT_DIR="${2:?--prepare-toolroot requires a directory}"
      shift 2
      ;;
    --buildroot-host)
      BUILDROOT_HOST_DIR="${2:?--buildroot-host requires a directory}"
      shift 2
      ;;
    --print-env)
      PRINT_ENV=1
      shift
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "package-helper.sh: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

validate_dedicated_toolroot_path() {
  local raw="$1"
  if [ -z "$raw" ] || [ "${raw#/}" = "$raw" ]; then
    echo "package-helper.sh: toolroot must be an absolute path: $raw" >&2
    exit 1
  fi
  local norm
  norm="$(python3 -c 'import os, sys; print(os.path.realpath(os.path.abspath(sys.argv[1])))' "$raw")"
  case "$norm" in
    /|/home|/Users|/root|/etc|/var|/tmp|/private/tmp|/proc|/sys|/dev|/run|/opt)
      echo "package-helper.sh: forbidden host directory as toolroot: $norm" >&2
      exit 1
      ;;
  esac
  if [ -n "${HOME:-}" ]; then
    local real_home
    real_home="$(python3 -c 'import os, sys; print(os.path.realpath(os.path.abspath(sys.argv[1])))' "$HOME")"
    if [ "$norm" = "$real_home" ] || [ "${real_home#"$norm"/}" != "$real_home" ] || [ "${norm#"$real_home"/}" != "$norm" ]; then
      echo "package-helper.sh: toolroot must not equal, contain, or reside inside HOME ($real_home): $norm" >&2
      exit 1
    fi
  fi
}

copy_into_toolroot() {
  local root="$1"
  local host_path="$2"
  local rel="${host_path#/}"
  case "$rel" in
    bin/*) rel="usr/$rel" ;;
    sbin/*) rel="usr/bin/${rel#sbin/}" ;;
    lib/*) rel="usr/$rel" ;;
    lib64/*) rel="usr/$rel" ;;
  esac
  local dst="$root/$rel"
  if [ -e "$dst" ] || [ -L "$dst" ]; then
    return 0
  fi
  local real_src
  real_src="$(readlink -f "$host_path" 2>/dev/null || true)"
  if [ -z "$real_src" ] || [ ! -f "$real_src" ]; then
    return 0
  fi
  mkdir -p "$(dirname "$dst")"
  cp -p "$real_src" "$dst"
}

copy_ldd_deps() {
  local root="$1"
  local bin_path="$2"
  local line token real_lib
  while IFS= read -r line; do
    for token in $line; do
      case "$token" in
        /*)
          copy_into_toolroot "$root" "$token"
          real_lib="$(readlink -f "$token" 2>/dev/null || true)"
          if [ -n "$real_lib" ] && [ -f "$real_lib" ]; then
            copy_into_toolroot "$root" "$real_lib"
          fi
          ;;
      esac
    done
  done < <(ldd "$bin_path" 2>/dev/null || true)
}

prepare_toolroot() {
  local root="$1"
  if [ "$(uname -s)" != "Linux" ]; then
    echo "package-helper.sh: --prepare-toolroot is supported on Linux only" >&2
    exit 1
  fi
  validate_dedicated_toolroot_path "$root"
  mkdir -p "$root"/{usr/bin,usr/sbin,usr/lib,usr/lib64,usr/include,etc,tmp,dev,proc}
  for pair in "bin:usr/bin" "sbin:usr/bin" "lib:usr/lib" "lib64:usr/lib64"; do
    local link_name="${pair%%:*}"
    local link_target="${pair#*:}"
    if [ ! -L "$root/$link_name" ] && [ ! -e "$root/$link_name" ]; then
      ln -s "$link_target" "$root/$link_name"
    fi
  done

  local tools=(
    make gmake sh bash dash gcc cc cpp c++ g++
    as ld ld.bfd ar nm strip ranlib objcopy objdump readelf rustc
    bison yacc flex lex m4 pkg-config pkgconf
    tar xz unxz gzip gunzip bzip2 zstd
    sed awk gawk grep egrep fgrep sort cut tr cat
    cmp diff mkdir rm rmdir mv cp chmod chown ln
    find xargs uname env dirname basename head tail
    wc expr true false test '[' printf echo touch
    readlink realpath install which pwd tee mktemp date
    comm uniq paste sleep nproc getconf bc perl python3 ldconfig
  )
  local tool found real_path
  local sys_path="/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"
  for tool in "${tools[@]}"; do
    found="$(PATH="$sys_path" command -v "$tool" 2>/dev/null || true)"
    if [ -z "$found" ]; then
      continue
    fi
    real_path="$(readlink -f "$found" 2>/dev/null || true)"
    if [ -z "$real_path" ] || [ ! -f "$real_path" ]; then
      continue
    fi
    copy_into_toolroot "$root" "$real_path"
    if [ ! -e "$root/usr/bin/$tool" ] && [ ! -L "$root/usr/bin/$tool" ]; then
      ln -s "$real_path" "$root/usr/bin/$tool"
    fi
    copy_ldd_deps "$root" "$real_path"
  done

  local prog prog_path
  for prog in cc1 collect2 as ld; do
    prog_path="$(gcc -print-prog-name="$prog" 2>/dev/null || true)"
    case "$prog_path" in
      /*)
        copy_into_toolroot "$root" "$prog_path"
        real_path="$(readlink -f "$prog_path" 2>/dev/null || true)"
        if [ -n "$real_path" ] && [ -f "$real_path" ]; then
          copy_into_toolroot "$root" "$real_path"
          copy_ldd_deps "$root" "$real_path"
        fi
        ;;
    esac
  done

  local opt_dir
  for opt_dir in /usr/lib/gcc /usr/libexec/gcc /usr/include /usr/share/bison; do
    if [ -d "$opt_dir" ]; then
      mkdir -p "$root/${opt_dir#/}"
      cp -aT "$opt_dir" "$root/${opt_dir#/}"
    fi
  done

  local match
  shopt -s nullglob
  for match in \
    /usr/lib64/*crt*.o /usr/lib64/libc* /usr/lib64/libm* /usr/lib64/libgcc* \
    /usr/lib64/libpthread* /usr/lib64/libdl* /usr/lib64/libresolv* /usr/lib64/ld-linux* \
    /usr/lib/x86_64-linux-gnu/*crt*.o /usr/lib/x86_64-linux-gnu/libc* /usr/lib/x86_64-linux-gnu/libm*; do
    copy_into_toolroot "$root" "$match"
  done
  shopt -u nullglob
  if [ -f /etc/ld.so.cache ]; then
    copy_into_toolroot "$root" /etc/ld.so.cache
  fi

  if command -v bwrap >/dev/null 2>&1; then
    local smoke_out
    smoke_out="$(bwrap \
      --ro-bind "$root" / \
      --tmpfs /tmp \
      --unshare-net \
      --die-with-parent \
      --clearenv \
      --setenv PATH "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
      --setenv HOME "/tmp" \
      --setenv TMPDIR "/tmp" \
      --setenv LC_ALL "C" \
      --setenv SHELL "/bin/sh" \
      --setenv CONFIG_SHELL "/bin/sh" \
      --chdir /tmp \
      make --version)"
    if ! printf '%s\n' "$smoke_out" | grep -q "GNU Make"; then
      echo "package-helper.sh: toolroot smoke check did not report GNU Make: $smoke_out" >&2
      exit 1
    fi
  fi
}

GOOS_VAL="${TARGET_GOOS:-$(go env GOOS)}"
GOARCH_VAL="${TARGET_GOARCH:-$(go env GOARCH)}"
REV="$(git -C "$REPO_ROOT" rev-parse --short HEAD 2>/dev/null || echo nogit)"

if [ "$UNIQUE_DIR" -eq 1 ]; then
  if [ -n "$OUT_BIN" ]; then
    echo "package-helper.sh: cannot combine --out and --unique-dir" >&2
    exit 2
  fi
  BASE_TMP="${TMPDIR:-/tmp}"
  PKG_DIR="$(mktemp -d "${BASE_TMP%/}/s4wave-kconfig-eval-${GOOS_VAL}-${GOARCH_VAL}-XXXXXX")"
  OUT_BIN="$PKG_DIR/spacewave-kconfig-eval"
elif [ -z "$OUT_BIN" ]; then
  OUT_BIN="$REPO_ROOT/.tmp/os-kconfig-eval/${GOOS_VAL}-${GOARCH_VAL}-${REV}/spacewave-kconfig-eval"
fi

mkdir -p "$(dirname "$OUT_BIN")"
(
  cd "$REPO_ROOT"
  CGO_ENABLED=0 GOOS="$GOOS_VAL" GOARCH="$GOARCH_VAL" GOMAXPROCS="${GOMAXPROCS:-2}" GOWORK=off \
    go build -mod=readonly -tags=purego -trimpath -ldflags='-s -w' \
    -o "$OUT_BIN" ./os/cmd/spacewave-kconfig-eval
)
chmod 0755 "$OUT_BIN"

if [ "$GOOS_VAL" = "linux" ] && command -v readelf >/dev/null 2>&1; then
  if readelf -l "$OUT_BIN" | grep -Eq 'INTERP|DYNAMIC'; then
    echo "package-helper.sh: expected static binary for $OUT_BIN" >&2
    exit 1
  fi
fi

if command -v sha256sum >/dev/null 2>&1; then
  sha256sum "$OUT_BIN" > "${OUT_BIN}.sha256"
elif command -v shasum >/dev/null 2>&1; then
  shasum -a 256 "$OUT_BIN" > "${OUT_BIN}.sha256"
fi

if [ -n "$TOOLROOT_DIR" ]; then
  prepare_toolroot "$TOOLROOT_DIR"
fi

if [ -n "$BUILDROOT_HOST_DIR" ]; then
  if [ "${BUILDROOT_HOST_DIR#/}" = "$BUILDROOT_HOST_DIR" ] || [ ! -d "$BUILDROOT_HOST_DIR/bin" ]; then
    echo "package-helper.sh: invalid --buildroot-host directory (must be absolute with bin/): $BUILDROOT_HOST_DIR" >&2
    exit 1
  fi
fi

if [ "$PRINT_ENV" -eq 1 ]; then
  printf 'SPACEWAVE_KCONFIG_HELPER_BIN=%q\n' "$OUT_BIN"
  if [ -n "$TOOLROOT_DIR" ]; then
    printf 'SPACEWAVE_KCONFIG_TOOL_ROOT=%q\n' "$TOOLROOT_DIR"
  fi
  if [ -n "$BUILDROOT_HOST_DIR" ]; then
    printf 'SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR=%q\n' "$BUILDROOT_HOST_DIR"
  fi
else
  printf '%s\n' "$OUT_BIN"
fi
