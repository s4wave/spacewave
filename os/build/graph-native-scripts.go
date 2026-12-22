package os_build

// nativePackageBuildScript runs real offline Buildroot per-package compilation
// (BR2_PER_PACKAGE_DIRECTORIES=y) in an isolated Forge Sandbox.
//
// Key invariants enforced by this script:
//   - Restores transitive predecessor deltas (delta.tar.zst / delta.tar /
//     legacy per-package.tar) into one shared /tmp/work/pre tree, preserving
//     POSIX modes, symlinks, hardlinks, and empty directories without
//     duplicating sysroots across direct dependencies.
//   - Restores transitive predecessor Buildroot stamps (.stamp_* and
//     .files-list*.txt) into /tmp/work/out/build and touches them in Buildroot
//     phase order after staging .config/linux.config so GNU Make never reruns
//     any prerequisite (including kconfig packages).
//   - Fails closed if Buildroot's make log reports building any package other
//     than $SW_PKG_NAME.
//   - Mirrors read-only /tmp/in/dl into writable /tmp/work/dl via zero-byte
//     symlinks so Buildroot's flock .lock succeeds offline.
//   - Runs inside disk-backed /tmp/out/.work (cleaned on EXIT) with a /tmp/work
//     symlink so fixed embedded /tmp/work/* paths stay valid without tmpfs OOM.
//   - Propagates BR2_EXTERNAL and SW_TARGET_OPT (BR2_TARGET_OPTIMIZATION),
//     preserves custom linux.config and linux.fragment handling, exports actual
//     post-build Kbuild linux.config and kernel.release when SW_PKG_NAME=linux
//     (never falling back to /tmp/in/cfg/*), and always writes a bounded
//     (<= 1 MiB) pkg.log tail on both success and failure.
//   - Captures ONLY $SW_PKG_NAME's own file/directory delta (using Buildroot's
//     .files-list*.txt plus newly created or mode-changed directories/entries)
//     alongside stamps.tar, optional images.tar, and meta.json.
const nativePackageBuildScript = `set -eu
WORK_ROOT="/tmp/out/.work"
mkdir -p "$WORK_ROOT/out/per-package" "$WORK_ROOT/out/build" "$WORK_ROOT/out/images" \
  "$WORK_ROOT/pre/host" "$WORK_ROOT/pre/target" "$WORK_ROOT/home" "$WORK_ROOT/ccache" \
  "$WORK_ROOT/dl" /tmp/out/pkg
rm -rf /tmp/work
ln -sfn "$WORK_ROOT" /tmp/work
export HOME="$WORK_ROOT/home"
export TMPDIR="$WORK_ROOT"
export BR2_CCACHE_DIR="$WORK_ROOT/ccache"
: > "$WORK_ROOT/pkg.log"
: > /tmp/out/pkg.log

cleanup() {
  rc=$?
  if [ -f "$WORK_ROOT/pkg.log" ]; then
    tail -c 1048576 "$WORK_ROOT/pkg.log" > /tmp/out/pkg.log 2>/dev/null || true
    if [ "$rc" -ne 0 ]; then
      tail -n 200 "$WORK_ROOT/pkg.log" >&2 || true
    fi
  fi
  rm -rf "$WORK_ROOT"
  exit "$rc"
}
trap cleanup EXIT

fail() {
  printf '%s\n' "$1" >> "$WORK_ROOT/pkg.log"
  exit 2
}

stream_to_log() {
  log_file="$1"
  shift
  pipe_path="$WORK_ROOT/make.pipe"
  rm -f "$pipe_path"
  if mkfifo "$pipe_path" 2>/dev/null; then
    tee -a "$log_file" < "$pipe_path" &
    tee_pid=$!
    rc=0
    "$@" > "$pipe_path" 2>&1 || rc=$?
    wait "$tee_pid" 2>/dev/null || true
    rm -f "$pipe_path"
    return "$rc"
  fi
  "$@" >> "$log_file" 2>&1
}

find_dep_dir() {
  dep="$1"
  if [ -d "/tmp/in/deps/$dep" ]; then
    printf '%s' "/tmp/in/deps/$dep"
  elif [ -d "/tmp/in/ancestors/$dep" ]; then
    printf '%s' "/tmp/in/ancestors/$dep"
  fi
}

extract_delta() {
  depdir="$1"
  dest="$2"
  if [ -f "$depdir/delta.tar.zst" ]; then
    zstd -dc "$depdir/delta.tar.zst" | tar --keep-directory-symlink -xpf - -C "$dest"
  elif [ -f "$depdir/delta.tar" ]; then
    tar --keep-directory-symlink -xpf "$depdir/delta.tar" -C "$dest"
  elif [ -f "$depdir/per-package.tar" ]; then
    tar --keep-directory-symlink -xpf "$depdir/per-package.tar" -C "$dest"
  fi
  if [ -f "$depdir/whiteouts.txt" ]; then
    while IFS= read -r wpath; do
      [ -n "$wpath" ] || continue
      rm -rf "$dest/$wpath"
    done < "$depdir/whiteouts.txt"
  fi
}

restore_predecessors() {
  ordered="${SW_PKG_TRANSITIVE_DEPS:-${SW_PKG_DEPS:-}}"
  old_ifs="$IFS"
  IFS=','
  for dep in $ordered; do
    IFS="$old_ifs"
    [ -n "$dep" ] || continue
    depdir=$(find_dep_dir "$dep")
    [ -n "$depdir" ] || continue
    extract_delta "$depdir" "$WORK_ROOT/pre"
    if [ -f "$depdir/stamps.tar" ]; then
      tar --keep-directory-symlink -xpf "$depdir/stamps.tar" -C "$WORK_ROOT/out"
    fi
    if [ -f "$depdir/images.tar" ]; then
      tar --keep-directory-symlink -xpf "$depdir/images.tar" -C "$WORK_ROOT/out/images"
    fi
    IFS=','
  done
  IFS="$old_ifs"
}

touch_restored_stamps() {
  if [ ! -d "$WORK_ROOT/out/build" ]; then
    return 0
  fi
  for s in \
    .stamp_downloaded .stamp_actual_downloaded .stamp_extracted .stamp_patched \
    .stamp_dotconfig .stamp_kconfig_fixup_done .stamp_configured .stamp_built \
    .stamp_host_installed .stamp_staging_installed .stamp_target_installed \
    .stamp_images_installed .stamp_installed; do
    find "$WORK_ROOT/out/build" -maxdepth 2 -name "$s" -exec touch {} + 2>/dev/null || true
  done
}

# Handle Buildroot rootfs target nodes (rootfs-common, rootfs-cpio) by
# verifying their declared host rootfs tool dependencies and emitting a rootfs
# target descriptor for native Buildroot assembly.
if [ "${SW_PKG_TYPE:-}" = "rootfs" ]; then
  restore_predecessors
  if [ -z "$(ls -A "$WORK_ROOT/pre/host" 2>/dev/null || true)" ] && [ -n "${SW_PKG_DEPS:-}" ]; then
    fail "rootfs node $SW_PKG_NAME received empty predecessor host tool tree"
  fi
  printf '%s\n' "$SW_PKG_NAME" > /tmp/out/pkg/rootfs-target.txt
  printf '{"pkg":"%s","type":"rootfs","reuse_key":"%s"}\n' \
    "$SW_PKG_NAME" "${SW_PKG_REUSE_KEY:-}" > /tmp/out/pkg/meta.json
  printf 'verified rootfs target %s host tool predecessors\n' "$SW_PKG_NAME" >> "$WORK_ROOT/pkg.log"
  exit 0
fi

# Unpack symlink-preserving skiffos archive into $WORK_ROOT/skiffos when staged.
SKIFF_ROOT="/tmp/in/skiffos"
if [ -f /tmp/in/skiffos/skiffos.tar ]; then
  mkdir -p "$WORK_ROOT/skiffos"
  tar --keep-directory-symlink -xpf /tmp/in/skiffos/skiffos.tar -C "$WORK_ROOT/skiffos"
  SKIFF_ROOT="$WORK_ROOT/skiffos"
fi

# Locate pinned read-only Buildroot tree.
BR_DIR=""
if [ -f /tmp/in/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/buildroot"
elif [ -f "$SKIFF_ROOT/buildroot/Makefile" ]; then
  BR_DIR="$SKIFF_ROOT/buildroot"
elif [ -f /opt/buildroot/Makefile ]; then
  BR_DIR="/opt/buildroot"
else
  fail "missing pinned Buildroot Makefile under /tmp/in/buildroot, /tmp/in/skiffos/buildroot, or /opt/buildroot"
fi

# Stage Buildroot .config and optional custom linux.config or linux.fragment.
if [ -f /tmp/in/cfg/buildroot.config ]; then
  cp /tmp/in/cfg/buildroot.config "$WORK_ROOT/out/.config"
elif [ -f /tmp/in/cfg/.config ]; then
  cp /tmp/in/cfg/.config "$WORK_ROOT/out/.config"
else
  fail "missing pinned Buildroot config under /tmp/in/cfg"
fi

set --
if [ -n "${SW_BR2_EXTERNAL:-}" ]; then
  set -- "$@" "BR2_EXTERNAL=$SW_BR2_EXTERNAL"
elif [ -n "${BR2_EXTERNAL:-}" ]; then
  set -- "$@" "BR2_EXTERNAL=$BR2_EXTERNAL"
elif [ -f "$SKIFF_ROOT/configs-base/pre/buildroot_ext/external.desc" ]; then
  set -- "$@" "BR2_EXTERNAL=$SKIFF_ROOT/configs-base/pre/buildroot_ext"
fi
if [ -n "${SW_TARGET_OPT:-}" ]; then
  set -- "$@" "BR2_TARGET_OPTIMIZATION=${SW_TARGET_OPT}"
fi
if [ -f /tmp/in/resolved/linux.config ]; then
  cp /tmp/in/resolved/linux.config "$WORK_ROOT/linux.config"
  set -- "$@" \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES= \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE="$WORK_ROOT/linux.config"
elif [ -f /tmp/in/cfg/linux.config ]; then
  cp /tmp/in/cfg/linux.config "$WORK_ROOT/linux.config"
  set -- "$@" \
    BR2_LINUX_KERNEL_USE_DEFCONFIG= \
    BR2_LINUX_KERNEL_USE_ARCH_DEFAULT_CONFIG= \
    BR2_LINUX_KERNEL_USE_CUSTOM_CONFIG=y \
    BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES= \
    BR2_LINUX_KERNEL_CUSTOM_CONFIG_FILE="$WORK_ROOT/linux.config"
elif [ -f /tmp/in/resolved/linux.fragment ] || [ -f /tmp/in/cfg/linux.fragment ]; then
  if [ -f /tmp/in/resolved/linux.fragment ]; then
    cp /tmp/in/resolved/linux.fragment "$WORK_ROOT/linux.fragment"
  else
    cp /tmp/in/cfg/linux.fragment "$WORK_ROOT/linux.fragment"
  fi
  CUR_FRAGS=$(sed -n 's/^BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="\(.*\)"$/\1/p' "$WORK_ROOT/out/.config" | tail -n 1)
  case " $CUR_FRAGS " in
    *" $WORK_ROOT/linux.fragment "*|*" /tmp/work/linux.fragment "*|*" /tmp/in/cfg/linux.fragment "*) NEW_FRAGS="$CUR_FRAGS" ;;
    *) NEW_FRAGS="${CUR_FRAGS:+${CUR_FRAGS} }$WORK_ROOT/linux.fragment" ;;
  esac
  sed -i '/^BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES=/d' "$WORK_ROOT/out/.config"
  printf 'BR2_LINUX_KERNEL_CONFIG_FRAGMENT_FILES="%s"\n' "$NEW_FRAGS" >> "$WORK_ROOT/out/.config"
fi
if grep -q '^BR2_REPRODUCIBLE=y$' "$WORK_ROOT/out/.config" 2>/dev/null; then
  set -- "$@" BR2_REPRODUCIBLE=y
fi

# Restore transitive predecessor deltas, stamps, and images, then touch restored
# stamps so they are >= staged .config and /tmp/in/* files.
restore_predecessors
touch_restored_stamps

# Snapshot pre-existing image filenames so only newly installed images export.
: > "$WORK_ROOT/pre-images.list"
if [ -d "$WORK_ROOT/out/images" ]; then
  (cd "$WORK_ROOT/out/images" && find . -mindepth 1 | LC_ALL=C sort > "$WORK_ROOT/pre-images.list")
fi

# Rewrite any absolute symlinks under $WORK_ROOT/pre pointing to another
# package's per-package dir (for example host-gettext-tiny's share/gettext
# symlink) and any libtool .la references to ephemeral predecessor build
# directories (for example liburcu.la referencing build/liburcu-*/.../liburcu-common.la)
# so they resolve inside $SW_PKG_NAME's own PPD.
if command -v python3 >/dev/null 2>&1; then
  python3 - "$WORK_ROOT/pre" "$WORK_ROOT/out/per-package/$SW_PKG_NAME/" <<'PY'
import os, re, sys
pre, dst_prefix = sys.argv[1], sys.argv[2]
pat = re.compile(r"^/(?:tmp/work|tmp/out/\.work)/out/per-package/[^/]+/")
la_pat = re.compile(r"/(?:tmp/work|tmp/out/\.work)/out/build/[^\s'\"]+/([^\s'\"/]+\.la)")
for sub in ("host", "target"):
    base = os.path.join(pre, sub)
    if not os.path.isdir(base):
        continue
    for root, dirs, files in os.walk(base, followlinks=False):
        rel_dir = os.path.relpath(root, pre)
        for name in dirs + files:
            p = os.path.join(root, name)
            if os.path.islink(p):
                tgt = os.readlink(p)
                if pat.match(tgt):
                    new_tgt = pat.sub(dst_prefix, tgt, count=1)
                    os.unlink(p)
                    os.symlink(new_tgt, p)
                continue
            if sub == "host" and name.endswith(".la") and os.path.isfile(p):
                with open(p, "r", errors="surrogateescape") as f:
                    text = f.read()
                if "/out/build/" not in text:
                    continue
                def repl(m):
                    sib = m.group(1)
                    if os.path.isfile(os.path.join(root, sib)):
                        return dst_prefix + rel_dir + "/" + sib
                    return m.group(0)
                updated = la_pat.sub(repl, text)
                if updated != text:
                    with open(p, "w", errors="surrogateescape") as f:
                        f.write(updated)
PY
fi

# Symlink every transitive predecessor per-package dir to the single merged
# $WORK_ROOT/pre tree so Buildroot's prepare-per-package-directory hardlinks
# from it with zero sysroot duplication and any ancestor ELF RPATH resolves.
old_ifs="$IFS"
IFS=','
for dep in ${SW_PKG_TRANSITIVE_DEPS:-${SW_PKG_DEPS:-}}; do
  IFS="$old_ifs"
  [ -n "$dep" ] || continue
  ln -sfn "$WORK_ROOT/pre" "$WORK_ROOT/out/per-package/$dep"
  IFS=','
done
IFS="$old_ifs"

# Mirror read-only /tmp/in/dl into writable $WORK_ROOT/dl via zero-byte symlinks
# so Buildroot's flock $($(PKG)_DL_DIR)/.lock succeeds offline.
if [ -d /tmp/in/dl ]; then
  if cp -as /tmp/in/dl/. "$WORK_ROOT/dl/" 2>/dev/null; then
    :
  else
    (
      cd /tmp/in/dl
      find . -type d | while IFS= read -r d; do
        mkdir -p "$WORK_ROOT/dl/$d"
      done
      find . \( -type f -o -type l \) | while IFS= read -r f; do
        ln -sf "/tmp/in/dl/$f" "$WORK_ROOT/dl/$f"
      done
    )
  fi
fi

# Execute Buildroot's native make for ONLY $SW_PKG_NAME while streaming live output.
if ! stream_to_log "$WORK_ROOT/pkg.log" \
  make -C "$BR_DIR" O="$WORK_ROOT/out" \
  BR2_PER_PACKAGE_DIRECTORIES=y \
  BR2_DL_DIR="$WORK_ROOT/dl" \
  BR2_CCACHE_DIR="$WORK_ROOT/ccache" \
  BR2_JLEVEL="${SW_JLEVEL:-4}" \
  SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1700000000}" \
  "$@" \
  "$SW_PKG_NAME"; then
  exit 2
fi

# Fail closed if Buildroot executed any prerequisite package inside this Task.
bad_prereq=$(awk -v pkg="$SW_PKG_NAME" '
  /^>>> / {
    sub(/^>>> /, "")
    if ($0 ~ /^  /) next
    name = $1
    if (name != pkg && name != "") {
      print name
      exit 0
    }
  }
' "$WORK_ROOT/pkg.log" || true)
if [ -n "$bad_prereq" ]; then
  fail "prerequisite package $bad_prereq unexpectedly rebuilt inside $SW_PKG_NAME"
fi

# Locate this package's Buildroot stamp directory.
STAMP_REL="${SW_PKG_STAMP_DIR:-}"
if [ -z "$STAMP_REL" ] || [ ! -d "$WORK_ROOT/out/$STAMP_REL" ]; then
  for cand in "$WORK_ROOT/out/build/$SW_PKG_NAME" "$WORK_ROOT/out/build/$SW_PKG_NAME"-*; do
    if [ -d "$cand" ] && [ -f "$cand/.stamp_installed" ]; then
      STAMP_REL="build/$(basename "$cand")"
      break
    fi
  done
fi

# Capture this package's Buildroot stamps, .files-list*.txt, and kconfig .config
# (used by TARGET_FINALIZE_HOOKS such as BUSYBOX_INSTALL_ADD_TO_SHELLS).
if [ -n "$STAMP_REL" ] && [ -d "$WORK_ROOT/out/$STAMP_REL" ]; then
  stamp_files=$(cd "$WORK_ROOT/out" && find "$STAMP_REL" -maxdepth 1 \( -name '.stamp_*' -o -name '.files-list*.txt' -o -name '.config' \) | LC_ALL=C sort)
  if [ -n "$stamp_files" ]; then
    printf '%s\n' "$stamp_files" > "$WORK_ROOT/stamps.list"
    tar --no-recursion --verbatim-files-from \
      --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
      -cf /tmp/out/pkg/stamps.tar -C "$WORK_ROOT/out" --files-from="$WORK_ROOT/stamps.list" >> "$WORK_ROOT/pkg.log" 2>&1
  fi
fi

# Capture ONLY $SW_PKG_NAME's own delta from $WORK_ROOT/out/per-package/$SW_PKG_NAME
# (preserving modes, symlinks, hardlinks, empty dirs, and whiteouts without
# duplicating predecessor sysroots).
PPD_DIR="$WORK_ROOT/out/per-package/$SW_PKG_NAME"
DELTA_COUNT=0
if [ -d "$PPD_DIR" ]; then
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$PPD_DIR" "$WORK_ROOT/pre" "$WORK_ROOT/out/$STAMP_REL" "$WORK_ROOT/delta.list" "$WORK_ROOT/whiteouts.list" <<'PY'
import os, stat, sys

ppd, pre, sdir, delta_out, whiteout_out = sys.argv[1:6]
delta = set()

def add_files_list(fname, prefix):
    p = os.path.join(sdir, fname) if sdir else ""
    if not p or not os.path.isfile(p):
        return
    with open(p, "r", errors="surrogateescape") as f:
        for line in f:
            line = line.rstrip("\r\n")
            if "," not in line:
                continue
            _, rel = line.split(",", 1)
            rel = rel.lstrip("./")
            if not rel:
                continue
            full_rel = os.path.normpath(os.path.join(prefix, rel))
            if full_rel.startswith(".."):
                continue
            if os.path.lexists(os.path.join(ppd, full_rel)):
                delta.add(full_rel)

add_files_list(".files-list.txt", "target")
add_files_list(".files-list-host.txt", "host")
# Detect staging subdir under host/*/sysroot
staging_prefix = ""
host_dir = os.path.join(ppd, "host")
if os.path.isdir(host_dir):
    for entry in sorted(os.listdir(host_dir)):
        cand = os.path.join(host_dir, entry, "sysroot")
        if os.path.isdir(cand) and not os.path.islink(cand):
            staging_prefix = os.path.join("host", entry, "sysroot")
            break
if staging_prefix:
    add_files_list(".files-list-staging.txt", staging_prefix)

# Walk ppd to include new/mode-changed directories and any file/symlink absent
# from pre (while excluding unmodified predecessor files and PPD_FIXUP_PATHS
# text-only edits that did not appear in .files-list*.txt).
for sub in ("host", "target"):
    base = os.path.join(ppd, sub)
    if not os.path.isdir(base):
        continue
    for root, dirs, files in os.walk(base, followlinks=False):
        rel_root = os.path.relpath(root, ppd)
        pre_root = os.path.join(pre, rel_root)
        st_cur = os.lstat(root)
        if not os.path.lexists(pre_root):
            delta.add(rel_root)
        else:
            st_pre = os.lstat(pre_root)
            if stat.S_IMODE(st_cur.st_mode) != stat.S_IMODE(st_pre.st_mode):
                delta.add(rel_root)
        for name in dirs:
            p_cur = os.path.join(root, name)
            rel = os.path.relpath(p_cur, ppd)
            if os.path.islink(p_cur):
                if not os.path.lexists(os.path.join(pre, rel)):
                    delta.add(rel)
        for name in files:
            p_cur = os.path.join(root, name)
            rel = os.path.relpath(p_cur, ppd)
            if not os.path.lexists(os.path.join(pre, rel)):
                delta.add(rel)

# Ensure parent directories of newly added entries exist if absent from pre.
parents = set()
for rel in list(delta):
    cur = os.path.dirname(rel)
    while cur and cur != ".":
        if not os.path.lexists(os.path.join(pre, cur)) and os.path.lexists(os.path.join(ppd, cur)):
            parents.add(cur)
        cur = os.path.dirname(cur)
delta |= parents

# Detect whiteouts (paths present in pre that disappeared from ppd).
whiteouts = []
for sub in ("host", "target"):
    pre_base = os.path.join(pre, sub)
    if not os.path.isdir(pre_base):
        continue
    for root, dirs, files in os.walk(pre_base, followlinks=False):
        for name in files:
            if name.startswith("_sysconfigdata") and name.endswith(".pyc"):
                continue
            p_pre = os.path.join(root, name)
            rel = os.path.relpath(p_pre, pre)
            if not os.path.lexists(os.path.join(ppd, rel)):
                whiteouts.append(rel)

with open(delta_out, "w", errors="surrogateescape") as f:
    for item in sorted(delta):
        f.write(item + "\n")
with open(whiteout_out, "w", errors="surrogateescape") as f:
    for item in sorted(whiteouts):
        f.write(item + "\n")
PY
  else
    # POSIX fallback when python3 is absent: capture all entries under ppd.
    (cd "$PPD_DIR" && find . -mindepth 1 | sed 's|^\./||' | LC_ALL=C sort > "$WORK_ROOT/delta.list")
    : > "$WORK_ROOT/whiteouts.list"
  fi

  DELTA_COUNT=$(wc -l < "$WORK_ROOT/delta.list" | tr -d ' ')
  if [ "$DELTA_COUNT" -gt 0 ]; then
    if command -v zstd >/dev/null 2>&1; then
      tar --no-recursion --verbatim-files-from \
        --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
        -cf - -C "$PPD_DIR" --files-from="$WORK_ROOT/delta.list" 2>> "$WORK_ROOT/pkg.log" \
        | zstd -1 -T1 --no-progress -o /tmp/out/pkg/delta.tar.zst 2>> "$WORK_ROOT/pkg.log"
    else
      tar --no-recursion --verbatim-files-from \
        --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
        -cf /tmp/out/pkg/delta.tar -C "$PPD_DIR" --files-from="$WORK_ROOT/delta.list" >> "$WORK_ROOT/pkg.log" 2>&1
    fi
  fi
  if [ -s "$WORK_ROOT/whiteouts.list" ]; then
    cp "$WORK_ROOT/whiteouts.list" /tmp/out/pkg/whiteouts.txt
  fi
fi

# Capture newly installed images (if any) into images.tar (symlink-safe for StoreOutputTree).
if [ -d "$WORK_ROOT/out/images" ]; then
  (cd "$WORK_ROOT/out/images" && find . -mindepth 1 | LC_ALL=C sort > "$WORK_ROOT/post-images.list")
  comm -13 "$WORK_ROOT/pre-images.list" "$WORK_ROOT/post-images.list" | sed 's|^\./||' > "$WORK_ROOT/new-images.list"
  if [ -s "$WORK_ROOT/new-images.list" ]; then
    tar --no-recursion --verbatim-files-from \
      --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
      -cf /tmp/out/pkg/images.tar -C "$WORK_ROOT/out/images" --files-from="$WORK_ROOT/new-images.list" >> "$WORK_ROOT/pkg.log" 2>&1
  fi
fi

# Export actual post-build Linux Kbuild .config and kernel.release when
# building the linux kernel package (never falling back to /tmp/in/cfg/*).
if [ "${SW_PKG_NAME:-}" = "linux" ]; then
  kbuild_dir=""
  if [ -n "$STAMP_REL" ] && [ -d "$WORK_ROOT/out/$STAMP_REL" ]; then
    kbuild_dir="$WORK_ROOT/out/$STAMP_REL"
  else
    for kcand in "$WORK_ROOT/out/build/linux" "$WORK_ROOT/out/build/linux-"*; do
      [ -d "$kcand" ] || continue
      kbase=$(basename "$kcand")
      case "$kbase" in
        linux-headers|linux-headers-*|linux-firmware|linux-firmware-*) continue ;;
        linux-pam|linux-pam-*|linux-tools|linux-tools-*) continue ;;
        linux-backports|linux-backports-*|linux-serial-test|linux-serial-test-*) continue ;;
      esac
      if [ -f "$kcand/.config" ] || [ -f "$kcand/include/config/kernel.release" ]; then
        kbuild_dir="$kcand"
        break
      fi
    done
  fi
  if [ -n "$kbuild_dir" ]; then
    if [ -f "$kbuild_dir/.config" ] && [ ! -L "$kbuild_dir/.config" ] && [ -s "$kbuild_dir/.config" ]; then
      cp "$kbuild_dir/.config" /tmp/out/pkg/linux.config
    fi
    krel="$kbuild_dir/include/config/kernel.release"
    if [ -f "$krel" ] && [ ! -L "$krel" ] && [ -s "$krel" ]; then
      cp "$krel" /tmp/out/pkg/kernel.release
    fi
  fi
fi

# Write structured package metadata so every package (including virtual ones)
# publishes a verified non-empty output tree.
printf '{"pkg":"%s","version":"%s","type":"%s","virtual":%s,"stamp_dir":"%s","delta_entries":%s,"reuse_key":"%s"}\n' \
  "$SW_PKG_NAME" "${SW_PKG_VERSION:-}" "${SW_PKG_TYPE:-}" "${SW_PKG_VIRTUAL:-false}" \
  "$STAMP_REL" "$DELTA_COUNT" "${SW_PKG_REUSE_KEY:-}" > /tmp/out/pkg/meta.json
`

// nativeGraphAssembleScript merges per-package outputs in declared topological
// order into /tmp/out/images inside disk-backed /tmp/out/.work (cleaned on
// EXIT, with a /tmp/work symlink preserving fixed embedded paths). When rootfs
// targets and Buildroot config are present, it restores the merged per-package
// tree and stamps once (avoiding 214x sysroot duplication) and executes
// Buildroot's native target-finalize, rootfs-*, and target-post-image with
// BR2_EXTERNAL + SW_TARGET_OPT preserved and zero package recompilation.
const nativeGraphAssembleScript = `set -eu
WORK_ROOT="/tmp/out/.work"
mkdir -p "$WORK_ROOT/out/per-package" "$WORK_ROOT/out/build" "$WORK_ROOT/out/images" \
  "$WORK_ROOT/pre/host" "$WORK_ROOT/pre/target" "$WORK_ROOT/home" "$WORK_ROOT/ccache" \
  "$WORK_ROOT/dl" /tmp/out/images
rm -rf /tmp/work
ln -sfn "$WORK_ROOT" /tmp/work
export HOME="$WORK_ROOT/home"
export TMPDIR="$WORK_ROOT"
export BR2_CCACHE_DIR="$WORK_ROOT/ccache"
: > "$WORK_ROOT/assemble.log"
: > /tmp/out/assemble.log

cleanup() {
  rc=$?
  if [ -f "$WORK_ROOT/assemble.log" ]; then
    tail -c 1048576 "$WORK_ROOT/assemble.log" > /tmp/out/assemble.log 2>/dev/null || true
    if [ "$rc" -ne 0 ]; then
      tail -n 200 "$WORK_ROOT/assemble.log" >&2 || true
    fi
  fi
  rm -rf "$WORK_ROOT"
  exit "$rc"
}
trap cleanup EXIT

fail() {
  printf '%s\n' "$1" >> "$WORK_ROOT/assemble.log"
  exit 2
}

merged=0
rootfs_targets=""
non_rootfs_pkgs=""
first_pkg=""
linux_pkgdir=""

if [ -d /tmp/in/pkgs ]; then
  for d in $(ls /tmp/in/pkgs | sort -V); do
    pkgdir="/tmp/in/pkgs/$d"
    pkgname=$(printf '%s' "$d" | sed 's/^[0-9]*-//')
    if [ "$pkgname" = "linux" ]; then
      linux_pkgdir="$pkgdir"
    fi
    if [ -f "$pkgdir/rootfs-target.txt" ]; then
      rt=$(cat "$pkgdir/rootfs-target.txt")
      if [ -n "$rt" ] && [ "$rt" != "rootfs-common" ]; then
        rootfs_targets="$rootfs_targets $rt"
      fi
      merged=$((merged + 1))
      continue
    fi
    non_rootfs_pkgs="$non_rootfs_pkgs $pkgname"
    if [ -z "$first_pkg" ]; then
      first_pkg="$pkgname"
    fi
    if [ -f "$pkgdir/delta.tar.zst" ]; then
      zstd -dc "$pkgdir/delta.tar.zst" | tar --keep-directory-symlink -xpf - -C "$WORK_ROOT/pre"
      merged=$((merged + 1))
    elif [ -f "$pkgdir/delta.tar" ]; then
      tar --keep-directory-symlink -xpf "$pkgdir/delta.tar" -C "$WORK_ROOT/pre"
      merged=$((merged + 1))
    elif [ -f "$pkgdir/per-package.tar" ]; then
      tar --keep-directory-symlink -xpf "$pkgdir/per-package.tar" -C "$WORK_ROOT/pre"
      merged=$((merged + 1))
    elif [ -f "$pkgdir/meta.json" ]; then
      merged=$((merged + 1))
    fi
    if [ -f "$pkgdir/whiteouts.txt" ]; then
      while IFS= read -r wpath; do
        [ -n "$wpath" ] || continue
        rm -rf "$WORK_ROOT/pre/$wpath"
      done < "$pkgdir/whiteouts.txt"
    fi
    if [ -f "$pkgdir/stamps.tar" ]; then
      tar --keep-directory-symlink -xpf "$pkgdir/stamps.tar" -C "$WORK_ROOT/out"
    fi
    if [ -f "$pkgdir/images.tar" ]; then
      tar --keep-directory-symlink -xpf "$pkgdir/images.tar" -C "$WORK_ROOT/out/images"
    fi
    for f in "$pkgdir"/*; do
      [ -f "$f" ] && [ ! -L "$f" ] || continue
      base=$(basename "$f")
      case "$base" in
        delta.tar.zst|delta.tar|per-package.tar|stamps.tar|images.tar|whiteouts.txt|meta.json|rootfs-target.txt)
          continue
          ;;
      esac
      cp "$f" "/tmp/out/images/$base"
      merged=$((merged + 1))
    done
  done
fi

if [ "$merged" -eq 0 ]; then
  fail "graph assembly received no package artifacts"
fi

# Unpack symlink-preserving skiffos archive into $WORK_ROOT/skiffos when staged.
SKIFF_ROOT="/tmp/in/skiffos"
if [ -f /tmp/in/skiffos/skiffos.tar ]; then
  mkdir -p "$WORK_ROOT/skiffos"
  tar --keep-directory-symlink -xpf /tmp/in/skiffos/skiffos.tar -C "$WORK_ROOT/skiffos"
  SKIFF_ROOT="$WORK_ROOT/skiffos"
fi

# Locate Buildroot tree if native rootfs finalization is requested.
BR_DIR=""
if [ -f /tmp/in/buildroot/Makefile ]; then
  BR_DIR="/tmp/in/buildroot"
elif [ -f "$SKIFF_ROOT/buildroot/Makefile" ]; then
  BR_DIR="$SKIFF_ROOT/buildroot"
elif [ -f /opt/buildroot/Makefile ]; then
  BR_DIR="/opt/buildroot"
fi

if [ -n "$rootfs_targets" ] && [ -n "$BR_DIR" ] && { [ -f /tmp/in/cfg/buildroot.config ] || [ -f /tmp/in/cfg/.config ]; }; then
  if [ -f /tmp/in/cfg/buildroot.config ]; then
    cp /tmp/in/cfg/buildroot.config "$WORK_ROOT/out/.config"
  else
    cp /tmp/in/cfg/.config "$WORK_ROOT/out/.config"
  fi

  # Restore minimal linux Kbuild metadata (.config, include/config/kernel.release,
  # and a kernelrelease Makefile target) from pkg-linux before touching stamps
  # so Buildroot's LINUX_RUN_DEPMOD target-finalize hook probes LINUX_VERSION_PROBED
  # and generates modules.dep/modules.alias without recompiling linux.
  if [ -n "$linux_pkgdir" ] && [ -f "$linux_pkgdir/kernel.release" ] && [ ! -L "$linux_pkgdir/kernel.release" ]; then
    linux_release=$(head -n 1 "$linux_pkgdir/kernel.release" | tr -d '\r')
    case "$linux_release" in
      ""|.*|*/*|*..*|*[!A-Za-z0-9._+-]*)
        fail "invalid linux kernel.release: $linux_release"
        ;;
    esac
    linux_stamp_dir=""
    if [ -f "$linux_pkgdir/meta.json" ] && [ ! -L "$linux_pkgdir/meta.json" ]; then
      linux_stamp_dir=$(sed -n 's/.*"stamp_dir"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$linux_pkgdir/meta.json" | head -n 1)
    fi
    if [ -z "$linux_stamp_dir" ]; then
      for kcand in "$WORK_ROOT/out/build/linux" "$WORK_ROOT/out/build/linux-"*; do
        [ -d "$kcand" ] && [ ! -L "$kcand" ] || continue
        kbase=$(basename "$kcand")
        case "$kbase" in
          linux-headers|linux-headers-*|linux-firmware|linux-firmware-*) continue ;;
          linux-pam|linux-pam-*|linux-tools|linux-tools-*) continue ;;
          linux-backports|linux-backports-*|linux-serial-test|linux-serial-test-*) continue ;;
        esac
        linux_stamp_dir="build/$kbase"
        break
      done
    fi
    if [ -n "$linux_stamp_dir" ]; then
      case "$linux_stamp_dir" in
        build/*)
          linux_stamp_base=${linux_stamp_dir#build/}
          case "$linux_stamp_base" in
            ""|.*|*/*|*..*|*[!A-Za-z0-9._+-]*)
              fail "invalid linux stamp_dir: $linux_stamp_dir"
              ;;
          esac
          ;;
        *)
          fail "invalid linux stamp_dir: $linux_stamp_dir"
          ;;
      esac
      linux_dir="$WORK_ROOT/out/$linux_stamp_dir"
      if [ -L "$linux_dir" ]; then
        fail "refusing symlinked linux build dir: $linux_stamp_dir"
      fi
      mkdir -p "$linux_dir/include/config"
      printf '%s\n' "$linux_release" > "$linux_dir/include/config/kernel.release"
      if [ -f "$linux_pkgdir/linux.config" ] && [ ! -L "$linux_pkgdir/linux.config" ]; then
        cp "$linux_pkgdir/linux.config" "$linux_dir/.config"
      fi
      if [ ! -f "$linux_dir/Makefile" ]; then
        printf '.PHONY: kernelrelease\nkernelrelease:\n\t@cat include/config/kernel.release\n' > "$linux_dir/Makefile"
      fi
    fi
  fi

  # Touch all restored package stamps in Buildroot phase order so target-finalize
  # never recompiles any package.
  for s in \
    .stamp_downloaded .stamp_actual_downloaded .stamp_extracted .stamp_patched \
    .stamp_dotconfig .stamp_kconfig_fixup_done .stamp_configured .stamp_built \
    .stamp_host_installed .stamp_staging_installed .stamp_target_installed \
    .stamp_images_installed .stamp_installed; do
    find "$WORK_ROOT/out/build" -maxdepth 2 -name "$s" -exec touch {} + 2>/dev/null || true
  done

  # Rewrite any absolute symlinks pointing into per-package/<pkg>/ so they
  # resolve directly inside $WORK_ROOT/out/ during host/target-finalize.
  if command -v python3 >/dev/null 2>&1; then
    python3 - "$WORK_ROOT/pre" "$WORK_ROOT/out/" <<'PY'
import os, re, sys
pre, dst_prefix = sys.argv[1], sys.argv[2]
pat = re.compile(r"^/(?:tmp/work|tmp/out/\.work)/out/per-package/[^/]+/")
for sub in ("host", "target"):
    base = os.path.join(pre, sub)
    if not os.path.isdir(base):
        continue
    for root, dirs, files in os.walk(base, followlinks=False):
        for name in dirs + files:
            p = os.path.join(root, name)
            if not os.path.islink(p):
                continue
            tgt = os.readlink(p)
            if pat.match(tgt):
                new_tgt = pat.sub(dst_prefix, tgt, count=1)
                os.unlink(p)
                os.symlink(new_tgt, p)
PY
  fi

  # Place the single topological-order merged tree under the first package and
  # empty per-package dirs for the rest so Buildroot's per-package-rsync copies
  # host/ and target/ ONCE instead of N times.
  if [ -n "$first_pkg" ]; then
    mv "$WORK_ROOT/pre" "$WORK_ROOT/out/per-package/$first_pkg"
    for p in $non_rootfs_pkgs; do
      [ "$p" = "$first_pkg" ] && continue
      mkdir -p "$WORK_ROOT/out/per-package/$p/host" "$WORK_ROOT/out/per-package/$p/target"
    done
  fi

  set --
  if [ -n "${SW_BR2_EXTERNAL:-}" ]; then
    set -- "$@" "BR2_EXTERNAL=$SW_BR2_EXTERNAL"
  elif [ -n "${BR2_EXTERNAL:-}" ]; then
    set -- "$@" "BR2_EXTERNAL=$BR2_EXTERNAL"
  elif [ -f "$SKIFF_ROOT/configs-base/pre/buildroot_ext/external.desc" ]; then
    set -- "$@" "BR2_EXTERNAL=$SKIFF_ROOT/configs-base/pre/buildroot_ext"
  fi
  if [ -n "${SW_TARGET_OPT:-}" ]; then
    set -- "$@" "BR2_TARGET_OPTIMIZATION=${SW_TARGET_OPT}"
  fi
  if grep -q '^BR2_REPRODUCIBLE=y$' "$WORK_ROOT/out/.config" 2>/dev/null; then
    set -- "$@" BR2_REPRODUCIBLE=y
  fi

  if [ -d /tmp/in/dl ]; then
    cp -as /tmp/in/dl/. "$WORK_ROOT/dl/" 2>/dev/null || true
  fi

  # SkiffOS pre_build.sh invokes tput smso/sgr0 under set -e; use xterm when available.
  if [ -f /usr/share/terminfo/x/xterm ]; then
    export TERM=xterm
  fi

  # Run Buildroot native finalization, rootfs generators, and post-image hooks.
  # shellcheck disable=SC2086
  if ! make -C "$BR_DIR" O="$WORK_ROOT/out" \
    BR2_PER_PACKAGE_DIRECTORIES=y \
    BR2_DL_DIR="$WORK_ROOT/dl" \
    BR2_CCACHE_DIR="$WORK_ROOT/ccache" \
    BR2_JLEVEL="${SW_JLEVEL:-4}" \
    SOURCE_DATE_EPOCH="${SOURCE_DATE_EPOCH:-1700000000}" \
    "$@" \
    target-finalize $rootfs_targets target-post-image >> "$WORK_ROOT/assemble.log" 2>&1; then
    exit 2
  fi

  # Fail closed if any package compiled inside assembly.
  bad_pkg=$(awk '
    /^>>> / {
      sub(/^>>> /, "")
      if ($0 ~ /^  /) next
      if ($0 ~ /(Extracting|Patching|Configuring|Building|Installing)/) {
        print $1
        exit 0
      }
    }
  ' "$WORK_ROOT/assemble.log" || true)
  if [ -n "$bad_pkg" ]; then
    fail "package $bad_pkg unexpectedly compiled during graph assembly"
  fi

  # Export all regular top-level images directly and archive any full images
  # directory (including firmware symlinks/subdirs) into images-tree.tar.
  has_special=0
  for f in "$WORK_ROOT/out/images"/*; do
    [ -e "$f" ] || [ -L "$f" ] || continue
    if [ -f "$f" ] && [ ! -L "$f" ]; then
      cp "$f" /tmp/out/images/
    else
      has_special=1
    fi
  done
  if [ "$has_special" -eq 1 ]; then
    tar --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
      -cf /tmp/out/images/images-tree.tar -C "$WORK_ROOT/out/images" .
  fi
else
  # Subgraph / non-rootfs mode: emit deterministic rootfs.tar and regular images.
  if [ -d "$WORK_ROOT/pre/target" ] && [ -n "$(ls -A "$WORK_ROOT/pre/target" 2>/dev/null || true)" ]; then
    tar --sort=name --mtime="@${SOURCE_DATE_EPOCH:-1700000000}" --owner=0 --group=0 --numeric-owner \
      -cf /tmp/out/images/rootfs.tar -C "$WORK_ROOT/pre/target" .
    if [ -f "$WORK_ROOT/pre/target/usr/bin/busybox" ] && [ ! -L "$WORK_ROOT/pre/target/usr/bin/busybox" ]; then
      cp "$WORK_ROOT/pre/target/usr/bin/busybox" /tmp/out/images/busybox
    elif [ -f "$WORK_ROOT/pre/target/bin/busybox" ] && [ ! -L "$WORK_ROOT/pre/target/bin/busybox" ]; then
      cp "$WORK_ROOT/pre/target/bin/busybox" /tmp/out/images/busybox
    fi
  fi
  if [ -d "$WORK_ROOT/out/images" ]; then
    for f in "$WORK_ROOT/out/images"/*; do
      if [ -f "$f" ] && [ ! -L "$f" ]; then
        cp "$f" /tmp/out/images/
      fi
    done
  fi
fi

(
  cd /tmp/out/images
  find . -maxdepth 1 -type f ! -name SHA256SUMS ! -name manifest.json \
    | sed 's|^\./||' | LC_ALL=C sort \
    | xargs -r sha256sum > "$WORK_ROOT/sha256sums.txt"
) || true
if [ -s "$WORK_ROOT/sha256sums.txt" ]; then
  cp "$WORK_ROOT/sha256sums.txt" /tmp/out/images/SHA256SUMS
fi
printf '{"board":"%s","graph_digest":"%s","packages":"%s"}\n' \
  "$SW_BOARD" "$SW_GRAPH_DIGEST" "$SW_PKG_ORDER" > /tmp/out/images/manifest.json
cp /tmp/out/images/manifest.json /tmp/out/manifest.json
printf 'assembled %d package outputs\n' "$merged" >> "$WORK_ROOT/assemble.log"
`
