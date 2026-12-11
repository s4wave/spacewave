FROM --platform=linux/amd64 debian:stable-slim

# The Zig tarball is the cross toolchain that compiles the helper shipped in
# every signed installer, so its bytes are pinned by the sha256 that
# https://ziglang.org/download/index.json publishes for this version. Update
# both values together.
ARG ZIG_VERSION=0.16.0
ARG ZIG_X86_64_LINUX_SHA256=70e49664a74374b48b51e6f3fdfbf437f6395d42509050588bd49abe52ba3d00

RUN apt-get update && apt-get install -y --no-install-recommends \
      ca-certificates curl xz-utils cmake ninja-build pkg-config \
      file \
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

WORKDIR /src
