FROM --platform=linux/amd64 debian:stable-slim

# The Zig tarball is the cross toolchain that compiles the helper shipped in
# every signed installer, so its bytes are pinned by the sha256 that
# https://ziglang.org/download/index.json publishes for this version. Update
# both values together.
ARG ZIG_VERSION=0.16.0
ARG ZIG_X86_64_LINUX_SHA256=70e49664a74374b48b51e6f3fdfbf437f6395d42509050588bd49abe52ba3d00

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl xz-utils cmake ninja-build pkg-config \
      file appstream \
    && rm -rf /var/lib/apt/lists/*

RUN dpkg --add-architecture arm64 \
    && apt-get update && apt-get install -y --no-install-recommends \
         libx11-dev libx11-dev:arm64 \
    && rm -rf /var/lib/apt/lists/*

RUN curl -fsSL https://ziglang.org/download/${ZIG_VERSION}/zig-x86_64-linux-${ZIG_VERSION}.tar.xz \
      -o /tmp/zig.tar.xz \
    && echo "${ZIG_X86_64_LINUX_SHA256}  /tmp/zig.tar.xz" | sha256sum -c - \
    && tar -xJ -C /opt -f /tmp/zig.tar.xz \
    && rm /tmp/zig.tar.xz \
    && ln -s /opt/zig-x86_64-linux-${ZIG_VERSION}/zig /usr/local/bin/zig

COPY cross/toolchains/zig-ar cross/toolchains/zig-ranlib /usr/local/bin/
RUN chmod +x /usr/local/bin/zig-ar /usr/local/bin/zig-ranlib

# appimagetool for AppImage packaging at release step 6. The AppImage ships
# with a FUSE-based runtime, but FUSE is not available inside this container;
# invocations set APPIMAGE_EXTRACT_AND_RUN=1 to sidestep that dep. The x86_64
# tool produces both amd64 and arm64 output when called with ARCH=<target>.
# Pinned to the aperturerobotics/appimagetool fork so the release is stable
# and the sha256 stays verifiable (upstream continuous moves under us).
#
# sha256 is verified BEFORE we patch the AppImage type-2 magic bytes. The
# patch zeros three bytes at ELF offset 8 ("AI\x02") that the kernel loader
# ignores but qemu-user's stricter ELF parser rejects as ENOEXEC; without
# it, running this container on a non-amd64 host (Docker Desktop under
# qemu emulation on darwin-arm64) fails with "exec format error". See
# https://github.com/AppImage/AppImageKit/issues/828.
#
# The zeroing uses `dd if=/dev/zero` rather than `printf '\x00'` because
# Debian's /bin/sh (dash) does not interpret `\x` hex escapes; dash would
# emit the literal 9-byte string "\x00\x00\x00" and the magic would stay
# non-zero, still tripping qemu-user on the next RUN.
ARG APPIMAGETOOL_VERSION=20260418
ARG APPIMAGETOOL_X86_64_SHA256=a15012a5f782b93d0e49df93f2ed584e19bb0e0e113d92df060f039c92cb9d94
RUN curl -fsSL \
      "https://github.com/aperturerobotics/appimagetool/releases/download/${APPIMAGETOOL_VERSION}/appimagetool-x86_64.AppImage" \
      -o /usr/local/bin/appimagetool \
    && echo "${APPIMAGETOOL_X86_64_SHA256}  /usr/local/bin/appimagetool" | sha256sum -c - \
    && dd if=/dev/zero of=/usr/local/bin/appimagetool bs=1 seek=8 count=3 conv=notrunc status=none \
    && chmod +x /usr/local/bin/appimagetool \
    && APPIMAGE_EXTRACT_AND_RUN=1 /usr/local/bin/appimagetool --version

# The AppImage runtime is the ELF at the head of every AppImage, so it is the
# first code that runs on a Linux user's machine. Left alone, appimagetool
# downloads it at pack time, unverified, from the moving `continuous` release
# of AppImage/type2-runtime. Fetch both architectures here and pin their bytes
# so build-appimage.sh can pass them with --runtime-file.
#
# These are the bytes of the `continuous` release as of 2026-10-19 (upstream
# commit fedfad51), which is what releases shipped before this pin. Upstream's
# only dated release (20251108) predates the change that creates extraction
# directories with mode 0700, so it is not used. When upstream moves
# `continuous`, this step fails on the checksum: read the upstream changes,
# then update both values together.
ARG APPIMAGE_RUNTIME_X86_64_SHA256=617aa77314d57c8b8e4fae9c3f0b35af7b30d5529cb69e98f64f92510ed98a46
ARG APPIMAGE_RUNTIME_AARCH64_SHA256=9a72a744d221576c9347ec074243acc5c3c7568896b12714e0e82e9f0bf47900
RUN mkdir -p /opt/appimage-runtime \
    && curl -fsSL \
      "https://github.com/AppImage/type2-runtime/releases/download/continuous/runtime-x86_64" \
      -o /opt/appimage-runtime/runtime-x86_64 \
    && curl -fsSL \
      "https://github.com/AppImage/type2-runtime/releases/download/continuous/runtime-aarch64" \
      -o /opt/appimage-runtime/runtime-aarch64 \
    && echo "${APPIMAGE_RUNTIME_X86_64_SHA256}  /opt/appimage-runtime/runtime-x86_64" | sha256sum -c - \
    && echo "${APPIMAGE_RUNTIME_AARCH64_SHA256}  /opt/appimage-runtime/runtime-aarch64" | sha256sum -c -

WORKDIR /src
