# The tile Step's image: 3DGS-PLY-3DTiles-Converter 0.6.5 on Node 22, which
# writes a PLY splat as a 3D Tiles tileset whose tiles are GLB with the
# KHR_gaussian_splatting extension, at levels of detail, and SplatTransform
# 3.12.0, which rewrites any other splat format as the PLY it reads.
# Build it with:
#   docker build --network host -t spacewave-scene-tile - < sdk/scene/capture/tile.Dockerfile
FROM node:22-trixie-slim
RUN npm install --global 3dgs-ply-3dtiles-converter@0.6.5 @playcanvas/splat-transform@3.12.0 \
 && npm cache clean --force
