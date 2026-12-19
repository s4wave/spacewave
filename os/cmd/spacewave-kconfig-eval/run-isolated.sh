#!/usr/bin/env bash
set -euo pipefail

# Run spacewave-kconfig-eval (or a make --version toolroot smoke check) strictly
# inside Linux Bubblewrap with NETWORK_MODE_NONE (--unshare-net), --clearenv,
# an explicit dedicated trusted tool root (never host / or user home), and
# read-only symlink-checked source mounts.

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

TOOLROOT="${SPACEWAVE_KCONFIG_TOOL_ROOT:-}"
HELPER_BIN="${SPACEWAVE_KCONFIG_HELPER_BIN:-}"
BUILDROOT_HOST_DIR="${SPACEWAVE_KCONFIG_BUILDROOT_HOST_DIR:-}"
AUTO_TOOLROOT=0
SMOKE_ONLY=0
OP=""
REQ_FILE=""
OUT_FILE=""
SRC_DIR=""
LINUX_SRC_DIR=""
LINUX_DL_DIR=""
SCRATCH_DIR=""

TEMP_TOOLROOT=""
TEMP_HELPER_DIR=""
TEMP_IO_DIR=""
TEMP_SCRATCH_DIR=""

cleanup() {
  [ -n "$TEMP_IO_DIR" ] && rm -rf "$TEMP_IO_DIR" || true
  [ -n "$TEMP_SCRATCH_DIR" ] && rm -rf "$TEMP_SCRATCH_DIR" || true
  [ -n "$TEMP_HELPER_DIR" ] && rm -rf "$TEMP_HELPER_DIR" || true
  [ -n "$TEMP_TOOLROOT" ] && rm -rf "$TEMP_TOOLROOT" || true
}
trap cleanup EXIT

usage() {
  cat <<'EOF'
Usage: run-isolated.sh [options]

Smoke mode:
  run-isolated.sh --smoke (--toolroot <dir> | --auto-toolroot)

Evaluation mode:
  run-isolated.sh --op <catalog|evaluate> --req <request.pb> --out <response.pb> \
    --src <staged-source-dir> (--toolroot <dir> | --auto-toolroot) \
    [--helper <bin>] [--linux-src <dir>] [--linux-dl <dir>] [--buildroot-host <dir>] [--scratch <dir>]

Options:
  --toolroot <dir>        Explicit dedicated trusted Kconfig tool root (never / or $HOME).
  --auto-toolroot         Build a private temporary dedicated tool root outside $HOME via package-helper.sh.
  --helper <bin>          Path to static spacewave-kconfig-eval binary (built automatically if omitted).
  --smoke                 Verify `make --version` succeeds inside Bubblewrap and exit.
  --op <op>               Operation passed to spacewave-kconfig-eval (catalog or evaluate).
  --req <file>            Protobuf EvaluateRequest file created by os/kconfig/sandbox.MarshalEvaluateRequest.
  --out <file>            Destination path for protobuf response.pb.
  --src <dir>             Read-only projected source directory (must contain zero escaping symlinks).
  --linux-src <dir>       Optional read-only Linux kernel source directory.
  --linux-dl <dir>        Optional read-only Linux tarball cache directory.
  --buildroot-host <dir>  Optional trusted Buildroot host/ cross-toolchain sysroot (mounted at /tmp/kconfig/buildroot-host).
  --scratch <dir>         Optional writable scratch directory (temporary if omitted).
  -h, --help              Show this help.
EOF
}

while [ $# -gt 0 ]; do
  case "$1" in
    --toolroot)
      TOOLROOT="${2:?--toolroot requires a directory}"
      shift 2
      ;;
    --auto-toolroot)
      AUTO_TOOLROOT=1
      shift
      ;;
    --helper)
      HELPER_BIN="${2:?--helper requires a path}"
      shift 2
      ;;
    --smoke)
      SMOKE_ONLY=1
      shift
      ;;
    --op)
      OP="${2:?--op requires catalog or evaluate}"
      shift 2
      ;;
    --req)
      REQ_FILE="${2:?--req requires a file}"
      shift 2
      ;;
    --out)
      OUT_FILE="${2:?--out requires a file}"
      shift 2
      ;;
    --src)
      SRC_DIR="${2:?--src requires a directory}"
      shift 2
      ;;
    --linux-src)
      LINUX_SRC_DIR="${2:?--linux-src requires a directory}"
      shift 2
      ;;
    --linux-dl)
      LINUX_DL_DIR="${2:?--linux-dl requires a directory}"
      shift 2
      ;;
    --buildroot-host)
      BUILDROOT_HOST_DIR="${2:?--buildroot-host requires a directory}"
      shift 2
      ;;
    --scratch)
      SCRATCH_DIR="${2:?--scratch requires a directory}"
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "run-isolated.sh: unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

if [ "$(uname -s)" != "Linux" ]; then
  echo "run-isolated.sh: Linux Bubblewrap runtime is required" >&2
  exit 1
fi
if ! command -v bwrap >/dev/null 2>&1; then
  echo "run-isolated.sh: bwrap is not installed" >&2
  exit 1
fi

validate_toolroot() {
  local raw="$1"
  if [ -z "$raw" ] || [ "${raw#/}" = "$raw" ] || [ ! -d "$raw" ]; then
    echo "run-isolated.sh: invalid dedicated toolroot: $raw" >&2
    exit 1
  fi
  local norm
  norm="$(readlink -f "$raw")"
  case "$norm" in
    /|/home|/Users|/root|/etc|/var|/tmp|/private/tmp|/proc|/sys|/dev|/run|/opt)
      echo "run-isolated.sh: forbidden host directory as toolroot: $norm" >&2
      exit 1
      ;;
  esac
  if [ -n "${HOME:-}" ]; then
    local real_home
    real_home="$(readlink -f "$HOME")"
    # A cross-toolchain may live below HOME, but must never expose HOME itself.
    if [ "$norm" = "$real_home" ] || [ "${real_home#"$norm"/}" != "$real_home" ] ||
      { [ "${2:-toolroot}" = toolroot ] && [ "${norm#"$real_home"/}" != "$norm" ]; }; then
      echo "run-isolated.sh: invalid relationship between ${2:-toolroot} and HOME ($real_home): $norm" >&2
      exit 1
    fi
  fi
}

validate_no_escaping_symlinks() {
  local dir="$1"
  python3 - "$dir" <<'PY'
import os, sys
def fail_walk(error: OSError) -> None:
    """An unreadable subtree cannot be approved for mounting."""
    raise error


root = os.path.realpath(sys.argv[1])
if not os.path.isdir(root):
    sys.stderr.write(f"run-isolated.sh: not a directory: {root}\n")
    sys.exit(1)
for dirpath, dirnames, filenames in os.walk(root, onerror=fail_walk):
    for name in list(dirnames) + list(filenames):
        p = os.path.join(dirpath, name)
        if os.path.islink(p):
            target = os.readlink(p)
            if os.path.isabs(target):
                sys.stderr.write(f"run-isolated.sh: escaping symlink {p} -> {target}\n")
                sys.exit(1)
            resolved = os.path.realpath(p)
            if not (resolved == root or resolved.startswith(root + os.sep)):
                sys.stderr.write(f"run-isolated.sh: escaping symlink {p} -> {target}\n")
                sys.exit(1)
PY
}

if [ "$AUTO_TOOLROOT" -eq 1 ]; then
  TEMP_TOOLROOT="$(mktemp -d "/tmp/s4wave-kconfig-toolroot-XXXXXX")"
  TOOLROOT="$TEMP_TOOLROOT"
  if [ "$SMOKE_ONLY" -eq 1 ]; then
    TEMP_HELPER_DIR="$(mktemp -d "/tmp/s4wave-kconfig-helper-XXXXXX")"
    "$SCRIPT_DIR/package-helper.sh" --out "$TEMP_HELPER_DIR/spacewave-kconfig-eval" --prepare-toolroot "$TOOLROOT" >/dev/null
  elif [ -z "$HELPER_BIN" ]; then
    TEMP_HELPER_DIR="$(mktemp -d "/tmp/s4wave-kconfig-helper-XXXXXX")"
    HELPER_BIN="$TEMP_HELPER_DIR/spacewave-kconfig-eval"
    "$SCRIPT_DIR/package-helper.sh" --out "$HELPER_BIN" --prepare-toolroot "$TOOLROOT" >/dev/null
  else
    TEMP_HELPER_DIR="$(mktemp -d "/tmp/s4wave-kconfig-helper-XXXXXX")"
    "$SCRIPT_DIR/package-helper.sh" --out "$TEMP_HELPER_DIR/spacewave-kconfig-eval" --prepare-toolroot "$TOOLROOT" >/dev/null
  fi
fi

validate_toolroot "$TOOLROOT"
if [ -n "$BUILDROOT_HOST_DIR" ]; then
  validate_toolroot "$BUILDROOT_HOST_DIR" buildroot-host
  BUILDROOT_HOST_DIR="$(readlink -f "$BUILDROOT_HOST_DIR")"
  validate_no_escaping_symlinks "$BUILDROOT_HOST_DIR"
  if [ ! -d "$BUILDROOT_HOST_DIR/bin" ] || [ -z "$(find "$BUILDROOT_HOST_DIR/bin" -mindepth 1 -print -quit)" ]; then
    echo "run-isolated.sh: invalid trusted --buildroot-host directory: $BUILDROOT_HOST_DIR" >&2
    exit 1
  fi
fi


if [ "$SMOKE_ONLY" -eq 1 ]; then
  exec bwrap \
    --ro-bind "$TOOLROOT" / \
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
    make --version
fi

if [ -z "$OP" ] || [ -z "$REQ_FILE" ] || [ -z "$OUT_FILE" ] || [ -z "$SRC_DIR" ]; then
  echo "run-isolated.sh: --op, --req, --out, and --src are required outside --smoke mode" >&2
  usage >&2
  exit 2
fi

if [ -z "$HELPER_BIN" ]; then
  TEMP_HELPER_DIR="$(mktemp -d "/tmp/s4wave-kconfig-helper-XXXXXX")"
  HELPER_BIN="$TEMP_HELPER_DIR/spacewave-kconfig-eval"
  "$SCRIPT_DIR/package-helper.sh" --out "$HELPER_BIN" >/dev/null
fi

if [ -L "$HELPER_BIN" ] || [ ! -f "$HELPER_BIN" ]; then
  echo "run-isolated.sh: helper must be a regular non-symlink file: $HELPER_BIN" >&2
  exit 1
fi

validate_no_escaping_symlinks "$SRC_DIR"
[ -n "$LINUX_SRC_DIR" ] && validate_no_escaping_symlinks "$LINUX_SRC_DIR"
[ -n "$LINUX_DL_DIR" ] && validate_no_escaping_symlinks "$LINUX_DL_DIR"

if [ -z "$SCRATCH_DIR" ]; then
  TEMP_SCRATCH_DIR="$(mktemp -d "/tmp/s4wave-kconfig-scratch-XXXXXX")"
  SCRATCH_DIR="$TEMP_SCRATCH_DIR"
fi
mkdir -p "$SCRATCH_DIR/home"

TEMP_IO_DIR="$(mktemp -d "/tmp/s4wave-kconfig-io-XXXXXX")"
cp "$REQ_FILE" "$TEMP_IO_DIR/request.pb"
chmod 0600 "$TEMP_IO_DIR/request.pb"

BWRAP_ARGS=(
  --ro-bind "$TOOLROOT" /
  --dev /dev
  --proc /proc
  --tmpfs /tmp
  --ro-bind "$(readlink -f "$SRC_DIR")" /tmp/kconfig/src
  --ro-bind "$HELPER_BIN" /tmp/kconfig/bin/kconfig-eval
  --bind "$(readlink -f "$SCRATCH_DIR")" /tmp/kconfig/scratch
  --bind "$TEMP_IO_DIR" /tmp/kconfig/io
)
if [ -n "$LINUX_SRC_DIR" ]; then
  BWRAP_ARGS+=(--ro-bind "$(readlink -f "$LINUX_SRC_DIR")" /tmp/kconfig/linux-src)
fi
if [ -n "$LINUX_DL_DIR" ]; then
  BWRAP_ARGS+=(--ro-bind "$(readlink -f "$LINUX_DL_DIR")" /tmp/kconfig/linux-dl)
fi
if [ -n "$BUILDROOT_HOST_DIR" ]; then
  BWRAP_ARGS+=(--ro-bind "$(readlink -f "$BUILDROOT_HOST_DIR")" /tmp/kconfig/buildroot-host)
fi

bwrap "${BWRAP_ARGS[@]}" \
  --unshare-net \
  --die-with-parent \
  --clearenv \
  --setenv PATH "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin" \
  --setenv HOME "/tmp/kconfig/scratch/home" \
  --setenv TMPDIR "/tmp" \
  --setenv LC_ALL "C" \
  --setenv SHELL "/bin/sh" \
  --setenv CONFIG_SHELL "/bin/sh" \
  --setenv NM "nm" \
  --setenv OBJCOPY "objcopy" \
  --setenv RUSTC "rustc" \
  --chdir /tmp/kconfig/scratch \
  /tmp/kconfig/bin/kconfig-eval \
  --op "$OP" \
  --req /tmp/kconfig/io/request.pb \
  --out /tmp/kconfig/io/response.pb

RESP_PATH="$TEMP_IO_DIR/response.pb"
if [ -L "$RESP_PATH" ] || [ ! -f "$RESP_PATH" ]; then
  echo "run-isolated.sh: missing or non-regular response.pb" >&2
  exit 1
fi
mkdir -p "$(dirname "$OUT_FILE")"
cp "$RESP_PATH" "${OUT_FILE}.tmp"
mv "${OUT_FILE}.tmp" "$OUT_FILE"
