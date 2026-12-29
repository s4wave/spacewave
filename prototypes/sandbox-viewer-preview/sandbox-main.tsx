import '@s4wave/web/style/app.css'

import { useEffect, useMemo, useReducer, useRef, useState } from 'react'
import { createRoot } from 'react-dom/client'
import { LuBug, LuTriangleAlert } from 'react-icons/lu'

import type { FrameSource } from '@s4wave/app/frame/play-frames.js'
import { SandboxViewerBody } from '@s4wave/app/sandbox/SandboxViewerBody.js'
import {
  createInitialSandboxViewerState,
  sandboxViewerReducer,
  type SandboxFixtureMetadata,
  type SandboxViewerActionId,
} from '@s4wave/app/sandbox/state.js'
import {
  Codec,
  type CursorImage,
  type FrameEvent,
  type Input,
} from '@s4wave/media/frametrack/frametrack.pb.js'
import { Button } from '@s4wave/web/ui/button.js'
import {
  SegmentedControl,
  type SegmentedOption,
} from '@s4wave/web/ui/SegmentedControl.js'

const kvmDesktop: SandboxFixtureMetadata = {
  name: 'Spacewave OS Desktop VM',
  backendId: 'kvm-qemu',
  isolationFloor: 'Hardware KVM VM',
  networkMode: 'Space only',
  deviceName: 'thumper',
  milliCpu: 6000,
  memoryBytes: 8 * 1024 * 1024 * 1024,
  gpuCards: 1,
  mounts: [
    {
      target: '/work',
      source: 'unixfs/repo-worktree',
      kind: 'unixfs',
      readOnly: false,
    },
    {
      target: '/mnt/hostbin',
      source: '/home/core/.local/bin',
      kind: 'host-bind',
      readOnly: true,
    },
  ],
  checkpointKeys: [
    'sandbox-checkpoint/cp-login',
    'sandbox-checkpoint/cp-chromium-ready',
  ],
  activeCheckpointKey: 'sandbox-checkpoint/cp-chromium-ready',
  errorMessage: '',
  crashLogText: '[   12.401] Kernel panic - not syncing: VFS root',
  lastFrameLabel: 'Last Wayland desktop frame (Retina H.264)',
  terminalLines: [
    '$ uname -a',
    'Linux 7.3.8+deb14-cloud-amd64 x86_64',
    '$ spacewave --version',
    'spacewave (AF_VSOCK GuestBridge, 733us ping, zero SSH)',
  ],
}

const browserWasi: SandboxFixtureMetadata = {
  name: 'Browser WasiVM Sandbox',
  backendId: 'wasm-vm',
  engine: 'wasivm',
  isolationFloor: 'WebAssembly VM',
  networkMode: 'None (offline)',
  deviceName: 'browser-local',
  milliCpu: 1000,
  memoryBytes: 512 * 1024 * 1024,
  gpuCards: 0,
  mounts: [
    {
      target: '/src',
      source: 'vm/image/wasivm/default',
      kind: 'unixfs',
      readOnly: true,
    },
  ],
  checkpointKeys: ['sandbox-checkpoint/wasi-base'],
  activeCheckpointKey: 'sandbox-checkpoint/wasi-base',
  errorMessage: '',
  crashLogText: 'wasm trap: unreachable executed in /bin/sh',
  lastFrameLabel: 'Last WasiVM frame',
  terminalLines: ['/bin/sh # ls /src', 'README.md  main.go'],
}

// Preset names the simulated sandbox the preview shows.
type Preset = 'kvm' | 'wasi'

// presetOptions labels each preset in the switcher.
const presetOptions: readonly SegmentedOption<Preset>[] = [
  { value: 'kvm', label: 'KVM desktop' },
  { value: 'wasi', label: 'Browser WasiVM' },
]

interface WinRect {
  x: number
  y: number
  w: number
  h: number
}

interface StrokePoint {
  x: number
  y: number
}

interface SavedGuestSnapshot {
  chromium: WinRect
  terminal: WinRect
  topWindow: 'chromium' | 'terminal'
  strokes: StrokePoint[][]
  clicks: number
  saveClicks: number
  typed: string
}

interface GuestSimState extends SavedGuestSnapshot {
  width: number
  height: number
  scaleMilli: number
  pointerX: number
  pointerY: number
  pointerDown: boolean
  dragMode: 'none' | 'chromium' | 'terminal' | 'sketch'
  dragOffsetX: number
  dragOffsetY: number
  lastClickX: number
  lastClickY: number
  lastClickAt: number
  frame: number
  lastAckWaitUs: number
  ackCount: number
  codecLabel: string
  resizeDirty: boolean
  lastRestoredLabel: string
}

function cloneSnapshot(s: SavedGuestSnapshot): SavedGuestSnapshot {
  return {
    chromium: { ...s.chromium },
    terminal: { ...s.terminal },
    topWindow: s.topWindow,
    strokes: s.strokes.map((line) => line.map((pt) => ({ ...pt }))),
    clicks: s.clicks,
    saveClicks: s.saveClicks,
    typed: s.typed,
  }
}

// GuestPalette holds the Spacewave theme colors the simulated guest paints
// with, read from the live CSS tokens so the canvas matches the chrome.
interface GuestPalette {
  wallpaperTop: string
  wallpaperBottom: string
  topbar: string
  topbarText: string
  topbarMuted: string
  window: string
  windowTerminal: string
  titlebar: string
  titlebarDrag: string
  border: string
  borderActive: string
  heading: string
  body: string
  muted: string
  primary: string
  primaryText: string
  pad: string
  brand: string
  success: string
  ink: string
}

// guestPaletteFallback mirrors the DESIGN.md hex values for a token the
// stylesheet has not emitted.
const guestPaletteFallback: GuestPalette = {
  wallpaperTop: '#141212',
  wallpaperBottom: '#0c0b0b',
  topbar: '#121212',
  topbarText: '#e8e3e3',
  topbarMuted: '#bcb5b5',
  window: '#1a1818',
  windowTerminal: '#0c0b0b',
  titlebar: '#2a2828',
  titlebarDrag: '#333030',
  border: '#2e2c2c',
  borderActive: '#464343',
  heading: '#ffffff',
  body: '#e1dddd',
  muted: '#bcb5b5',
  primary: '#cf2849',
  primaryText: '#ffffff',
  pad: '#161414',
  brand: '#ff9ea5',
  success: '#06ff8c',
  ink: '#0c0b0b',
}

// guestPaletteTokens maps each palette slot to its Spacewave theme token.
const guestPaletteTokens: Record<keyof GuestPalette, string> = {
  wallpaperTop: '--color-background-canvas',
  wallpaperBottom: '--color-background-dark',
  topbar: '--color-topbar-back',
  topbarText: '--color-text-secondary',
  topbarMuted: '--color-text-muted',
  window: '--color-background-card',
  windowTerminal: '--color-background-dark',
  titlebar: '--color-background-tertiary',
  titlebarDrag: '--color-muted',
  border: '--color-ui-border',
  borderActive: '--color-border',
  heading: '--color-foreground',
  body: '--color-foreground-alt',
  muted: '--color-text-muted',
  primary: '--color-primary',
  primaryText: '--color-primary-foreground',
  pad: '--color-background-card-alt',
  brand: '--color-brand',
  success: '--color-success',
  ink: '--color-background-dark',
}

let guestPaletteCache: GuestPalette | null = null

// guestPalette resolves the theme tokens once, after the stylesheet loads.
function guestPalette(): GuestPalette {
  if (guestPaletteCache) return guestPaletteCache
  const style = getComputedStyle(document.documentElement)
  const out = { ...guestPaletteFallback }
  for (const key of Object.keys(guestPaletteTokens) as Array<
    keyof GuestPalette
  >) {
    const value = style.getPropertyValue(guestPaletteTokens[key]).trim()
    if (value) out[key] = value
  }
  guestPaletteCache = out
  return out
}

// Fonts the guest paints with: the app's Manrope and Pragmasevka faces.
const fontSans = '"Manrope Variable", system-ui, -apple-system, sans-serif'
const fontMono = 'Pragmasevka, ui-monospace, SFMono-Regular, Menlo, monospace'

// Load both faces so the first canvas frames do not paint a fallback.
void document.fonts?.load(`13px ${fontSans}`)
void document.fonts?.load(`13px ${fontMono}`)

// Guest window geometry shared by drawing and pointer hit-testing.
const titlebarH = 36
const statusbarH = 34
const windowRadius = 8

interface Rect {
  x: number
  y: number
  w: number
  h: number
}

// chromiumLayout places the Save Space button and sketch pad inside the
// Chromium window, so drawing and hit-testing agree.
function chromiumLayout(r: WinRect): { save: Rect; pad: Rect } {
  const inset = 20
  const padY = r.y + titlebarH + 156
  return {
    save: { x: r.x + inset, y: r.y + titlebarH + 100, w: 128, h: 36 },
    pad: {
      x: r.x + inset,
      y: padY,
      w: r.w - inset * 2,
      h: Math.max(120, r.y + r.h - inset - padY),
    },
  }
}

// inside reports whether a guest point falls within a rect.
function inside(r: Rect, x: number, y: number): boolean {
  return x >= r.x && x <= r.x + r.w && y >= r.y && y <= r.y + r.h
}

function buildGuestCursor(controlled: boolean): CursorImage {
  const size = 28
  const c = document.createElement('canvas')
  c.width = size
  c.height = size
  const ctx = c.getContext('2d')!
  const pal = guestPalette()
  ctx.clearRect(0, 0, size, size)
  ctx.beginPath()
  ctx.moveTo(2, 2)
  ctx.lineTo(2, 22)
  ctx.lineTo(7.5, 17)
  ctx.lineTo(12.5, 25)
  ctx.lineTo(15.5, 23.5)
  ctx.lineTo(10.5, 15.5)
  ctx.lineTo(18, 15.5)
  ctx.closePath()
  ctx.fillStyle = controlled ? pal.success : pal.brand
  ctx.fill()
  ctx.lineWidth = 2
  ctx.strokeStyle = pal.ink
  ctx.stroke()
  const img = ctx.getImageData(0, 0, size, size)
  return {
    width: size,
    height: size,
    hotspotX: 2,
    hotspotY: 2,
    rgba: new Uint8Array(img.data.buffer),
    hidden: false,
    systemDefault: false,
  }
}

// drawWindowFrame paints a rounded window with a soft drop shadow and a
// title bar that names it.
function drawWindowFrame(
  ctx: CanvasRenderingContext2D,
  pal: GuestPalette,
  r: WinRect,
  title: string,
  fill: string,
  active: boolean,
  dragging: boolean,
): void {
  ctx.save()
  ctx.shadowColor = 'rgba(0, 0, 0, 0.5)'
  ctx.shadowBlur = 24
  ctx.shadowOffsetY = 8
  ctx.fillStyle = fill
  ctx.beginPath()
  ctx.roundRect(r.x, r.y, r.w, r.h, windowRadius)
  ctx.fill()
  ctx.restore()

  ctx.fillStyle = dragging ? pal.titlebarDrag : pal.titlebar
  ctx.beginPath()
  ctx.roundRect(r.x, r.y, r.w, titlebarH, [windowRadius, windowRadius, 0, 0])
  ctx.fill()

  ctx.strokeStyle = active ? pal.borderActive : pal.border
  ctx.lineWidth = 1
  ctx.beginPath()
  ctx.roundRect(r.x + 0.5, r.y + 0.5, r.w - 1, r.h - 1, windowRadius)
  ctx.stroke()

  ctx.fillStyle = active ? pal.heading : pal.muted
  ctx.font = `600 13px ${fontSans}`
  ctx.textBaseline = 'middle'
  ctx.fillText(title, r.x + 20, r.y + titlebarH / 2)
  ctx.textBaseline = 'alphabetic'
}

function drawChromiumWindow(
  ctx: CanvasRenderingContext2D,
  pal: GuestPalette,
  sim: GuestSimState,
  controlled: boolean,
  px: number,
  py: number,
): void {
  const r = sim.chromium
  const { save, pad } = chromiumLayout(r)
  drawWindowFrame(
    ctx,
    pal,
    r,
    'Chromium',
    pal.window,
    sim.topWindow === 'chromium',
    sim.dragMode === 'chromium',
  )

  // Page heading, hint, and counters.
  const left = save.x
  ctx.fillStyle = pal.heading
  ctx.font = `600 18px ${fontSans}`
  ctx.fillText('Spacewave', left, r.y + titlebarH + 34)
  ctx.fillStyle = pal.body
  ctx.font = `400 13px ${fontSans}`
  ctx.fillText(
    controlled
      ? 'Drag a title bar to move a window, draw in the pad, or type.'
      : 'Watching. Press Take Control to move windows, draw, and type.',
    left,
    r.y + titlebarH + 58,
  )
  ctx.fillStyle = pal.muted
  ctx.font = `400 12px ${fontMono}`
  ctx.fillText(
    `Clicks ${sim.clicks}  Saves ${sim.saveClicks}  Pointer ${px.toFixed(0)}, ${py.toFixed(0)}`,
    left,
    r.y + titlebarH + 78,
  )

  // Save Space button: primary fill, 90% on hover as the app Button does.
  const hovered = controlled && inside(save, px, py)
  ctx.save()
  ctx.globalAlpha = hovered ? 0.9 : 1
  ctx.fillStyle = pal.primary
  ctx.beginPath()
  ctx.roundRect(save.x, save.y, save.w, save.h, 6)
  ctx.fill()
  ctx.restore()
  ctx.fillStyle = pal.primaryText
  ctx.font = `600 13px ${fontSans}`
  ctx.textAlign = 'center'
  ctx.textBaseline = 'middle'
  ctx.fillText('Save Space', save.x + save.w / 2, save.y + save.h / 2)
  ctx.textAlign = 'start'
  ctx.textBaseline = 'alphabetic'

  // Sketch pad: an inset drawing surface with a brand outline while drawing.
  ctx.fillStyle = pal.pad
  ctx.beginPath()
  ctx.roundRect(pad.x, pad.y, pad.w, pad.h, 6)
  ctx.fill()
  ctx.strokeStyle = sim.dragMode === 'sketch' ? pal.brand : pal.border
  ctx.lineWidth = 1
  ctx.beginPath()
  ctx.roundRect(pad.x + 0.5, pad.y + 0.5, pad.w - 1, pad.h - 1, 6)
  ctx.stroke()
  if (sim.strokes.length === 0) {
    ctx.fillStyle = pal.muted
    ctx.font = `400 13px ${fontSans}`
    ctx.fillText(
      controlled ? 'Click and drag here to draw' : 'Sketch pad',
      pad.x + 12,
      pad.y + 24,
    )
  }

  ctx.save()
  ctx.beginPath()
  ctx.roundRect(pad.x + 1, pad.y + 1, pad.w - 2, pad.h - 2, 5)
  ctx.clip()
  ctx.strokeStyle = pal.brand
  ctx.lineWidth = 2.5
  ctx.lineCap = 'round'
  ctx.lineJoin = 'round'
  for (const stroke of sim.strokes) {
    if (stroke.length < 2) continue
    ctx.beginPath()
    ctx.moveTo(pad.x + stroke[0].x, pad.y + stroke[0].y)
    for (let i = 1; i < stroke.length; i++) {
      ctx.lineTo(pad.x + stroke[i].x, pad.y + stroke[i].y)
    }
    ctx.stroke()
  }
  ctx.restore()
}

// shellText breaks Pragmasevka's "--" ligature with a zero-width
// non-joiner, so flags read as a shell prints them.
function shellText(line: string): string {
  return line.replace(/-(?=-)/g, '-\u200c')
}

function drawTerminalWindow(
  ctx: CanvasRenderingContext2D,
  pal: GuestPalette,
  sim: GuestSimState,
): void {
  const r = sim.terminal
  drawWindowFrame(
    ctx,
    pal,
    r,
    'Terminal',
    pal.windowTerminal,
    sim.topWindow === 'terminal',
    sim.dragMode === 'terminal',
  )

  // Session transcript: commands in the success color, output in body text.
  const ackMs = (sim.lastAckWaitUs / 1000).toFixed(1)
  const lines = [
    '$ uname -a',
    'Linux 7.3.8+deb14-cloud-amd64 x86_64',
    '$ spacewave status',
    'Space connected (NET_SPACE_ONLY)',
    'GuestBridge AF_VSOCK ping: 733us',
    `FrameAck: ${sim.ackCount} ACKs (${ackMs}ms wait)`,
    ...(sim.lastRestoredLabel ? [`Restored: ${sim.lastRestoredLabel}`] : []),
  ]
  ctx.save()
  ctx.beginPath()
  ctx.rect(r.x, r.y + titlebarH, r.w, r.h - titlebarH)
  ctx.clip()
  ctx.font = `400 13px ${fontMono}`
  const lineH = 22
  const top = r.y + titlebarH + 28
  lines.forEach((line, i) => {
    ctx.fillStyle = line.startsWith('$') ? pal.success : pal.body
    ctx.fillText(shellText(line), r.x + 20, top + i * lineH)
  })
  ctx.fillStyle = pal.heading
  ctx.fillText(
    shellText(`$ ${sim.typed}_`),
    r.x + 20,
    top + (lines.length + 1) * lineH,
  )
  ctx.restore()
}

function drawGuestDesktop(
  canvas: HTMLCanvasElement,
  sim: GuestSimState,
  preset: Preset,
  controlled: boolean,
): void {
  const width = sim.width
  const height = sim.height
  if (canvas.width !== width || canvas.height !== height) {
    canvas.width = width
    canvas.height = height
  }
  const ctx = canvas.getContext('2d')!
  const pal = guestPalette()
  const scale = Math.max(1, sim.scaleMilli / 1000)
  const lw = width / scale
  const lh = height / scale
  ctx.setTransform(scale, 0, 0, scale, 0, 0)

  // Desktop wallpaper: a quiet vertical fall from canvas to dark.
  const grad = ctx.createLinearGradient(0, 0, 0, lh)
  grad.addColorStop(0, pal.wallpaperTop)
  grad.addColorStop(1, pal.wallpaperBottom)
  ctx.fillStyle = grad
  ctx.fillRect(0, 0, lw, lh)

  // Compositor status bar: session name left, stream data right.
  ctx.fillStyle = pal.topbar
  ctx.fillRect(0, 0, lw, statusbarH)
  ctx.fillStyle = pal.border
  ctx.fillRect(0, statusbarH - 1, lw, 1)
  ctx.textBaseline = 'middle'
  ctx.fillStyle = pal.topbarText
  ctx.font = `600 13px ${fontSans}`
  ctx.fillText(
    preset === 'kvm' ? 'Spacewave OS · KVM desktop' : 'Browser WasiVM',
    14,
    statusbarH / 2,
  )
  ctx.fillStyle = controlled ? pal.success : pal.topbarMuted
  ctx.font = `400 12px ${fontMono}`
  const ackMs = (sim.lastAckWaitUs / 1000).toFixed(1)
  const statusRight = `${sim.codecLabel}  ${width}x${height} @${scale.toFixed(1)}x  ACK ${ackMs}ms  #${sim.frame}`
  const metrics = ctx.measureText(statusRight)
  ctx.fillText(
    statusRight,
    Math.max(14, lw - metrics.width - 14),
    statusbarH / 2,
  )
  ctx.textBaseline = 'alphabetic'

  const px = sim.pointerX * lw
  const py = sim.pointerY * lh

  // Draw windows in z-order so the active window stays on top.
  if (sim.topWindow === 'chromium') {
    drawTerminalWindow(ctx, pal, sim)
    drawChromiumWindow(ctx, pal, sim, controlled, px, py)
  } else {
    drawChromiumWindow(ctx, pal, sim, controlled, px, py)
    drawTerminalWindow(ctx, pal, sim)
  }

  // Click ripple at the exact guest hit coordinates.
  const rippleAge = performance.now() - sim.lastClickAt
  if (sim.clicks > 0 && rippleAge >= 0 && rippleAge < 450) {
    const t = rippleAge / 450
    ctx.save()
    ctx.globalAlpha = 1 - t
    ctx.strokeStyle = pal.brand
    ctx.lineWidth = 2
    ctx.beginPath()
    ctx.arc(
      sim.lastClickX * lw,
      sim.lastClickY * lh,
      6 + t * 22,
      0,
      Math.PI * 2,
    )
    ctx.stroke()
    ctx.restore()
  }
}

async function selectH264Codec(
  width: number,
  height: number,
  hardwareAcceleration: HardwareAcceleration = 'prefer-hardware',
): Promise<{
  codec: string
  latencyMode?: LatencyMode
  hardwareAcceleration: HardwareAcceleration
} | null> {
  if (typeof VideoEncoder === 'undefined') return null
  const candidates = [
    'avc1.42e033',
    'avc1.420033',
    'avc1.4d0033',
    'avc1.640033',
    'avc1.640034',
    'avc1.640032',
    'avc1.4d002a',
    'avc1.64002a',
    'avc1.42001f',
  ]
  const modes: Array<LatencyMode | undefined> = ['realtime', undefined]
  for (const latencyMode of modes) {
    for (const codec of candidates) {
      try {
        const cfg: VideoEncoderConfig = {
          codec,
          width,
          height,
          bitrate: 8_000_000,
          framerate: 30,
          hardwareAcceleration,
          avc: { format: 'avc' },
          ...(latencyMode ? { latencyMode } : {}),
        }
        const support = await VideoEncoder.isConfigSupported(cfg)
        if (support.supported) {
          return { codec, latencyMode, hardwareAcceleration }
        }
      } catch {
        // try next profile
      }
    }
  }
  return null
}

function App() {
  const [preset, setPreset] = useState<Preset>('kvm')
  const stageHostRef = useRef<HTMLDivElement | null>(null)
  const initDpr = Math.min(4, Math.max(1, window.devicePixelRatio || 1))
  const initLw = Math.max(800, window.innerWidth)
  const initLh = Math.max(500, window.innerHeight - 130)

  const simRef = useRef<GuestSimState>({
    width: Math.max(640, Math.min(3840, Math.round(initLw * initDpr) & ~1)),
    height: Math.max(400, Math.min(2400, Math.round(initLh * initDpr) & ~1)),
    scaleMilli: Math.round(initDpr * 1000),
    chromium: { x: 24, y: 52, w: 660, h: 520 },
    terminal: { x: 708, y: 52, w: 460, h: 520 },
    topWindow: 'chromium',
    strokes: [],
    pointerX: 0.25,
    pointerY: 0.35,
    pointerDown: false,
    dragMode: 'none',
    dragOffsetX: 0,
    dragOffsetY: 0,
    clicks: 0,
    saveClicks: 0,
    lastClickX: 0.25,
    lastClickY: 0.35,
    lastClickAt: -1000,
    typed: 'spacewave --version',
    frame: 0,
    lastAckWaitUs: 0,
    ackCount: 0,
    codecLabel: 'H.264 WebCodecs',
    resizeDirty: false,
    lastRestoredLabel: '',
  })
  const savedCheckpointRef = useRef<SavedGuestSnapshot>(
    cloneSnapshot(simRef.current),
  )

  // Keep backing store matched 1:1 to physical Retina device pixels even in Watch mode.
  useEffect(() => {
    const el = stageHostRef.current
    if (!el) return
    const syncSize = () => {
      const dpr = Math.min(4, Math.max(1, window.devicePixelRatio || 1))
      // Account for SandboxActionBar + tab strip inside SandboxViewerBody (~92px)
      const w = Math.max(
        640,
        Math.min(3840, Math.round(el.clientWidth * dpr) & ~1),
      )
      const h = Math.max(
        400,
        Math.min(
          2400,
          Math.round(Math.max(300, el.clientHeight - 92) * dpr) & ~1,
        ),
      )
      const scaleMilli = Math.round(dpr * 1000)
      const sim = simRef.current
      if (
        w !== sim.width ||
        h !== sim.height ||
        scaleMilli !== sim.scaleMilli
      ) {
        sim.width = w
        sim.height = h
        sim.scaleMilli = scaleMilli
        sim.resizeDirty = true
      }
    }
    const ro = new ResizeObserver(syncSize)
    ro.observe(el)
    syncSize()
    return () => ro.disconnect()
  }, [])

  const metadata = preset === 'kvm' ? kvmDesktop : browserWasi
  const [state, dispatch] = useReducer(
    sandboxViewerReducer,
    {
      phase: 'running_watch',
      hasCheckpoint: true,
      activeCheckpointKey: metadata.activeCheckpointKey,
      checkpointKeys: metadata.checkpointKeys,
      backendId: metadata.backendId,
      deviceName: metadata.deviceName,
    },
    createInitialSandboxViewerState,
  )

  const frameSource = useMemo<FrameSource>(() => {
    const streamFrames = async function* (
      signal: AbortSignal,
      controlled: boolean,
    ): AsyncIterable<FrameEvent> {
      yield { state: { case: 'opened', value: {} } }
      yield { state: { case: 'cursor', value: buildGuestCursor(controlled) } }

      const canvas = document.createElement('canvas')
      const pending: FrameEvent[] = []
      let wake: (() => void) | null = null
      const notify = () => {
        const fn = wake
        wake = null
        fn?.()
      }

      let groupSeq = 1n
      let frameSeq = 1n
      let activeDescription: Uint8Array | undefined
      let encoder: VideoEncoder | null = null

      let triedSoftware = false
      const openEncoder = async (
        w: number,
        h: number,
        accel: HardwareAcceleration = 'prefer-hardware',
      ): Promise<boolean> => {
        if (encoder && encoder.state !== 'closed') {
          try {
            encoder.close()
          } catch {
            // ignore
          }
        }
        encoder = null
        activeDescription = undefined
        const chosen = await selectH264Codec(w, h, accel)
        if (!chosen) {
          simRef.current.codecLabel =
            typeof VideoEncoder === 'undefined'
              ? 'Lossless PNG (no VideoEncoder)'
              : 'Lossless PNG (Retina 1:1)'
          return false
        }
        simRef.current.codecLabel = `H.264 ${accel === 'prefer-software' ? 'SW' : 'HW'} (${chosen.codec})`
        groupSeq += 1n
        const enc = new VideoEncoder({
          output: (chunk, meta) => {
            const desc = meta?.decoderConfig?.description
            if (desc) {
              activeDescription =
                desc instanceof ArrayBuffer
                  ? new Uint8Array(desc.slice(0))
                  : new Uint8Array(
                      desc.buffer.slice(
                        desc.byteOffset,
                        desc.byteOffset + desc.byteLength,
                      ),
                    )
            }
            const data = new Uint8Array(chunk.byteLength)
            chunk.copyTo(data)
            const keyframe = chunk.type === 'key'
            if (keyframe && !activeDescription) return
            pending.push({
              state: {
                case: 'frame',
                value: {
                  format: keyframe
                    ? {
                        codec: Codec.H264_AVC,
                        width: w,
                        height: h,
                        decoderDescription: activeDescription,
                      }
                    : undefined,
                  frame: { data, keyframe, capturedAt: new Date() },
                  groupSequence: groupSeq,
                  frameSequence: frameSeq++,
                },
              },
            })
            notify()
          },
          error: () => {
            encoder = null
            if (!triedSoftware && accel !== 'prefer-software') {
              triedSoftware = true
              void openEncoder(w, h, 'prefer-software')
            } else {
              simRef.current.codecLabel = 'Lossless PNG (Retina 1:1)'
            }
          },
        })
        enc.configure({
          codec: chosen.codec,
          width: w,
          height: h,
          bitrate: 8_000_000,
          framerate: 30,
          hardwareAcceleration: chosen.hardwareAcceleration,
          avc: { format: 'avc' },
          ...(chosen.latencyMode ? { latencyMode: chosen.latencyMode } : {}),
        })
        encoder = enc
        return true
      }

      const useH264 = await openEncoder(
        simRef.current.width,
        simRef.current.height,
      )
      let framesSinceKey = 0
      let encodingFallback = false

      const pumpTimer = window.setInterval(async () => {
        if (signal.aborted) return
        const sim = simRef.current
        sim.frame += 1

        if (sim.resizeDirty && useH264) {
          sim.resizeDirty = false
          await openEncoder(sim.width, sim.height)
          framesSinceKey = 0
        }

        drawGuestDesktop(canvas, sim, preset, controlled)

        if (encoder && encoder.state === 'configured') {
          if (encoder.encodeQueueSize > 2) return
          const vf = new VideoFrame(canvas, {
            timestamp: Math.round(performance.now() * 1000),
          })
          try {
            const keyFrame = framesSinceKey === 0 || framesSinceKey >= 60
            encoder.encode(vf, { keyFrame })
            framesSinceKey = keyFrame ? 1 : framesSinceKey + 1
          } finally {
            vf.close()
          }
          return
        }

        // Lossless PNG fallback (zero 4:2:0 chroma blur on Retina text) when
        // the browser lacks an in-browser H.264 VideoEncoder.
        if (encodingFallback) return
        encodingFallback = true
        try {
          const blob = await new Promise<Blob | null>((resolve) =>
            canvas.toBlob((b) => resolve(b), 'image/png'),
          )
          if (!blob || signal.aborted) return
          const data = new Uint8Array(await blob.arrayBuffer())
          pending.push({
            state: {
              case: 'frame',
              value: {
                format: {
                  codec: Codec.JPEG,
                  width: sim.width,
                  height: sim.height,
                },
                frame: { data, keyframe: true, capturedAt: new Date() },
                groupSequence: groupSeq++,
                frameSequence: frameSeq++,
              },
            },
          })
          notify()
        } finally {
          encodingFallback = false
        }
      }, 33)

      signal.addEventListener(
        'abort',
        () => {
          clearInterval(pumpTimer)
          if (encoder && encoder.state !== 'closed') {
            try {
              encoder.close()
            } catch {
              // ignore
            }
          }
          notify()
        },
        { once: true },
      )

      try {
        while (!signal.aborted) {
          while (pending.length > 0) {
            yield pending.shift()!
          }
          await new Promise<void>((resolve) => {
            wake = resolve
          })
        }
      } finally {
        clearInterval(pumpTimer)
        if (encoder && encoder.state !== 'closed') {
          try {
            encoder.close()
          } catch {
            // ignore
          }
        }
      }
    }

    if (state.humanInput) {
      return {
        kind: 'control',
        open: (input: AsyncIterable<Input>, signal: AbortSignal) => {
          void (async () => {
            try {
              for await (const ev of input) {
                if (signal.aborted) break
                const sim = simRef.current
                if (ev.event?.case === 'pointer') {
                  const x = ev.event.value.x ?? sim.pointerX
                  const y = ev.event.value.y ?? sim.pointerY
                  const buttons = ev.event.value.buttons ?? 0
                  sim.pointerX = x
                  sim.pointerY = y

                  const scale = Math.max(1, sim.scaleMilli / 1000)
                  const lw = sim.width / scale
                  const lh = sim.height / scale
                  const lx = x * lw
                  const ly = y * lh

                  const pressedNow = buttons > 0 && !sim.pointerDown
                  const releasedNow = buttons === 0 && sim.pointerDown
                  sim.pointerDown = buttons > 0

                  if (pressedNow) {
                    sim.clicks += 1
                    sim.lastClickX = x
                    sim.lastClickY = y
                    sim.lastClickAt = performance.now()

                    const order: Array<'chromium' | 'terminal'> =
                      sim.topWindow === 'chromium'
                        ? ['chromium', 'terminal']
                        : ['terminal', 'chromium']

                    let handled = false
                    for (const win of order) {
                      const r = sim[win]
                      if (!inside(r, lx, ly)) continue
                      sim.topWindow = win
                      if (inside({ ...r, h: titlebarH }, lx, ly)) {
                        sim.dragMode = win
                        sim.dragOffsetX = lx - r.x
                        sim.dragOffsetY = ly - r.y
                        handled = true
                        break
                      }
                      if (win === 'chromium') {
                        const { save, pad } = chromiumLayout(r)
                        if (inside(save, lx, ly)) {
                          sim.saveClicks += 1
                          handled = true
                          break
                        }
                        if (inside(pad, lx, ly)) {
                          sim.dragMode = 'sketch'
                          sim.strokes.push([{ x: lx - pad.x, y: ly - pad.y }])
                          handled = true
                          break
                        }
                      }
                      handled = true
                      break
                    }
                    if (!handled) {
                      sim.dragMode = 'none'
                    }
                  } else if (buttons > 0 && sim.dragMode !== 'none') {
                    if (
                      sim.dragMode === 'chromium' ||
                      sim.dragMode === 'terminal'
                    ) {
                      const r = sim[sim.dragMode]
                      r.x = Math.max(
                        0,
                        Math.min(lw - 120, lx - sim.dragOffsetX),
                      )
                      r.y = Math.max(
                        statusbarH,
                        Math.min(lh - 60, ly - sim.dragOffsetY),
                      )
                    } else if (sim.dragMode === 'sketch') {
                      const { pad } = chromiumLayout(sim.chromium)
                      const active = sim.strokes.at(-1)
                      if (active) {
                        active.push({ x: lx - pad.x, y: ly - pad.y })
                      }
                    }
                  } else if (releasedNow) {
                    sim.dragMode = 'none'
                  }
                } else if (ev.event?.case === 'key' && ev.event.value.pressed) {
                  const k = ev.event.value.key ?? ''
                  if (k === 'Backspace') {
                    sim.typed = sim.typed.slice(0, -1)
                  } else if (k === 'Enter') {
                    sim.typed = ''
                  } else if (k.length === 1) {
                    sim.typed = (sim.typed + k).slice(-36)
                  }
                } else if (ev.event?.case === 'ack') {
                  sim.lastAckWaitUs =
                    ev.event.value.viewerWaitUs ?? sim.lastAckWaitUs
                  sim.ackCount += 1
                } else if (ev.event?.case === 'resize') {
                  const w = Math.max(
                    320,
                    Math.min(3840, (ev.event.value.width ?? sim.width) & ~1),
                  )
                  const h = Math.max(
                    240,
                    Math.min(2400, (ev.event.value.height ?? sim.height) & ~1),
                  )
                  const scaleMilli = Math.max(
                    1000,
                    Math.min(4000, ev.event.value.scaleMilli ?? sim.scaleMilli),
                  )
                  if (
                    w !== sim.width ||
                    h !== sim.height ||
                    scaleMilli !== sim.scaleMilli
                  ) {
                    sim.width = w
                    sim.height = h
                    sim.scaleMilli = scaleMilli
                    sim.resizeDirty = true
                  }
                }
              }
            } catch {
              // ignore stream cancel
            }
          })()
          return streamFrames(signal, true)
        },
      }
    }

    return {
      kind: 'view',
      open: (signal: AbortSignal) => streamFrames(signal, false),
    }
  }, [preset, state.humanInput])

  const onAction = (action: SandboxViewerActionId) => {
    switch (action) {
      case 'boot':
        dispatch({ type: 'click_boot' })
        setTimeout(() => dispatch({ type: 'guest_ready' }), 400)
        break
      case 'restore':
        dispatch({ type: 'click_restore' })
        setTimeout(() => {
          const restored = cloneSnapshot(savedCheckpointRef.current)
          Object.assign(simRef.current, restored, {
            dragMode: 'none' as const,
            lastRestoredLabel: state.activeCheckpointKey || 'checkpoint',
          })
          dispatch({ type: 'guest_ready' })
        }, 120)
        break
      case 'cancel':
        dispatch({ type: 'click_cancel' })
        break
      case 'stop':
        dispatch({ type: 'click_stop' })
        break
      case 'take_control':
        dispatch({ type: 'click_take_control' })
        break
      case 'release_control':
        dispatch({ type: 'click_release_control' })
        break
      case 'snapshot':
        dispatch({ type: 'click_snapshot' })
        savedCheckpointRef.current = cloneSnapshot(simRef.current)
        setTimeout(
          () =>
            dispatch({
              type: 'snapshot_done',
              checkpointKey: `sandbox-checkpoint/cp-${Date.now().toString().slice(-4)}`,
            }),
          300,
        )
        break
      case 'cold_boot_disk':
        dispatch({ type: 'click_cold_boot_disk' })
        setTimeout(() => dispatch({ type: 'guest_ready' }), 400)
        break
    }
  }

  // selectPreset switches the simulated sandbox and syncs its World record.
  const selectPreset = (next: Preset) => {
    const fixture = next === 'kvm' ? kvmDesktop : browserWasi
    setPreset(next)
    dispatch({
      type: 'world_sync',
      revision: next === 'kvm' ? 1n : 2n,
      payload: {
        phase: next === 'kvm' ? 'running_watch' : 'dormant',
        hasCheckpoint: true,
        hasCrashArtifacts: false,
        activeCheckpointKey: fixture.activeCheckpointKey,
        checkpointKeys: fixture.checkpointKeys,
        errorMessage: '',
        backendId: fixture.backendId,
        deviceName: fixture.deviceName,
      },
    })
  }

  // simulateAbiMismatch stops the guest, then fails its restore.
  const simulateAbiMismatch = () => {
    dispatch({ type: 'click_stop' })
    setTimeout(() => dispatch({ type: 'click_restore', abiMismatch: true }), 50)
  }

  // simulateCrash reports a guest kernel panic.
  const simulateCrash = () =>
    dispatch({ type: 'guest_crash', errorMessage: 'Kernel panic: VFS root' })

  return (
    <div className="bg-background-primary text-foreground flex h-screen w-screen flex-col">
      <header className="border-border bg-background-secondary flex shrink-0 flex-wrap items-center gap-x-4 gap-y-2 border-b px-3 py-2">
        <div className="flex min-w-0 items-baseline gap-2">
          <h1 className="truncate text-sm font-semibold">
            Sandbox viewer preview
          </h1>
          <span className="text-foreground-alt hidden text-xs sm:inline">
            Simulated guest, demo data
          </span>
        </div>
        <SegmentedControl
          label="Sandbox"
          options={presetOptions}
          value={preset}
          onChange={selectPreset}
          className="w-64"
        />
        <div
          role="group"
          aria-label="Simulate a failure"
          className="ml-auto flex flex-wrap items-center gap-2"
        >
          <Button variant="outline" size="sm" onClick={simulateAbiMismatch}>
            <LuTriangleAlert aria-hidden className="size-3.5 shrink-0" />
            Simulate ABI mismatch
          </Button>
          <Button variant="outline" size="sm" onClick={simulateCrash}>
            <LuBug aria-hidden className="size-3.5 shrink-0" />
            Simulate crash
          </Button>
        </div>
      </header>
      <div ref={stageHostRef} className="min-h-0 flex-1">
        <SandboxViewerBody
          state={state}
          metadata={metadata}
          frameSource={frameSource}
          onAction={onAction}
          onSelectTab={(tab) => dispatch({ type: 'select_tab', tab })}
          onDismissChangedElsewhere={() =>
            dispatch({ type: 'dismiss_changed_elsewhere' })
          }
        />
      </div>
    </div>
  )
}

createRoot(document.getElementById('root')!).render(<App />)
