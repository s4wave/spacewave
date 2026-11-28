# The poses Step's image: Debian's COLMAP 3.10, built without CUDA, which
# finds the camera of each frame on the CPU.
# Build it with:
#   docker build --network host -t spacewave-scene-poses - < sdk/scene/capture/poses.Dockerfile
FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends colmap \
 && rm -rf /var/lib/apt/lists/*
