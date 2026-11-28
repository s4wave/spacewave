# The frames Step's image: Debian's ffmpeg, which decodes a room video into
# JPEG frames for the poses Step.
# Build it with:
#   docker build --network host -t spacewave-scene-frames - < sdk/scene/capture/frames.Dockerfile
FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ffmpeg \
 && rm -rf /var/lib/apt/lists/*
