# The convert Step's image: SplatTransform 3.12.0 on Node 22, which writes a
# PLY splat as GLB with the KHR_gaussian_splatting extension.
# Build it with:
#   docker build --network host -t spacewave-scene-convert - < sdk/scene/capture/convert.Dockerfile
FROM node:22-trixie-slim
RUN npm install --global @playcanvas/splat-transform@3.12.0 \
 && npm cache clean --force
