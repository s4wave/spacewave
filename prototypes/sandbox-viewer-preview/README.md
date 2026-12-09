# Spacewave SandboxViewer Prototype

Interactive browser preview harness for `app/sandbox/SandboxViewerBody.tsx` and
`app/frame/FrameView.tsx` exercising:

- WebCodecs H.264 (`Codec.H264_AVC`, Level 5.1/5.2 HiDPI) with lossless PNG
  fallback when the browser lacks an in-browser H.264 `VideoEncoder`
- Zero-lag separate `CursorImage` CSS cursor plane with hotspot alignment
- Closed-loop `FrameAck` wait latency reporting
- Native Retina `DisplayResize` matching physical device pixels 1:1
- Draggable simulated desktop windows, freehand click-and-drag sketch pad,
  keyboard input, and live Checkpoint / Restore state snapshots

## Run

From the repository root:

```sh
bunx vite --config prototypes/sandbox-viewer-preview/vite.config.ts
```

Then open `http://127.0.0.1:5181/`.
