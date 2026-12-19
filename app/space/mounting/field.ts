import {
  FIELD_FS,
  FIELD_MAX_LIGHTS,
  FIELD_MAX_RINGS,
  FIELD_VS,
} from './field-shader.js'

// FieldElements are the DOM nodes the field drives. The canvas fills root;
// well, rim, halo and flash belong to the logo at the centre.
export interface FieldElements {
  root: HTMLElement
  canvas: HTMLCanvasElement
  well: HTMLElement
  rim: HTMLElement
  halo: HTMLElement
  flash: HTMLElement
}

// SpaceMountingField runs one engraved field from mount until exit or
// dispose.
export interface SpaceMountingField {
  // exit plays the Iris exit and resolves when the field is fully open. It
  // resolves at once under reduced motion, without WebGL2, or when the field
  // is hidden or off screen, since nobody would see the animation.
  exit(): Promise<void>
  // dispose stops the loop, observers and animations and releases the GL
  // context. Safe to call more than once.
  dispose(): void
}

const TAU = Math.PI * 2
const TILT = 0.42
const RATIO = 0.8
const COS_T = Math.cos(TILT)
const SIN_T = Math.sin(TILT)
const GROW = 1.72
const SPAN = 0.62
const PERIOD0 = 6
const WAVE_AMP = 4.2
const WAVE_LEN = 142
const WAVE_DAMP = 260
const WAVE_PERIOD = 7.3
const WAVE_MOD = 0.35
const WAVE_SPEED = 90
const WAVE_DRIFT = 0.045
const Z_ORBIT = 10
const TRAILS: readonly (readonly [number, number])[] = [
  [0.12, 0.3],
  [0.26, 0.1],
]
const BRAND = [1, 0.55, 0.6] as const
const EMBER = [1, 0.72, 0.45] as const
const ROSE = [1, 0.58, 0.82] as const
const COLORS = [BRAND, EMBER, BRAND, ROSE]
const PLANET = [
  [0.95, 0.45, 0.5],
  [0.95, 0.6, 0.4],
] as const
const RIM_FALL = 0.65
const RIM_GAIN = 1.28
const RIM_R0 = 30
const RIM_R1 = 42
const RIM_BASE = 0.24
const BREATH = 2
const HDR_HEAD = 2
const P3_SAT = 1.15
// The Iris exit: 0.2 s, the moons spooling up by 1 + 2e².
const EXIT_S = 0.2
const EXIT_SPOOL = 2

type RGB = readonly [number, number, number] | readonly number[]

interface Moon {
  ring: number
  th: number
  born: number
  col: RGB
  // hist holds [t, x, y] samples from the last 0.4 s for the trail lights.
  hist: [number, number, number][]
}

const smooth = (a: number, b: number, x: number) => {
  const t = Math.min(1, Math.max(0, (x - a) / (b - a)))
  return t * t * (3 - 2 * t)
}

// The rim's base layer: AnimatedLogo's gradient, dimmed so the moons carry
// the light.
const RIM_BASE_CSS =
  `radial-gradient(circle farthest-corner at 100% 0, rgba(255,140,153,${RIM_BASE}), transparent),` +
  `radial-gradient(circle farthest-corner at 0 100%, rgba(55,177,220,${RIM_BASE}), transparent),` +
  'radial-gradient(circle at 50% 50%, #0b1030 10%, #0a0d2a 80%)'

// cssColor writes a light colour as CSS. On P3 displays it converts to
// Display P3 and adds the saturation the shader gives its lights, so the rim
// matches the field.
function cssColor(c: RGB, a: number, p3: boolean): string {
  if (!p3) return `rgba(${c.map((x) => Math.round(255 * x)).join(',')},${a})`
  const lin = c.map((x) =>
    x <= 0.04045 ? x / 12.92 : ((x + 0.055) / 1.055) ** 2.4,
  )
  const q = [
    0.8224621 * lin[0] + 0.177538 * lin[1],
    0.0331941 * lin[0] + 0.9668058 * lin[1],
    0.0170827 * lin[0] + 0.0723974 * lin[1] + 0.9105199 * lin[2],
  ]
  const L = 0.2289746 * q[0] + 0.6917385 * q[1] + 0.0792869 * q[2]
  const p = q.map((x) => {
    const s = Math.min(1, Math.max(0, L + (x - L) * P3_SAT))
    return (
      s <= 0.0031308 ? 12.92 * s : 1.055 * s ** (1 / 2.4) - 0.055
    ).toFixed(3)
  })
  return `color(display-p3 ${p.join(' ')} / ${a})`
}

// startSpaceMountingField starts the field in els and returns its handle.
// Without WebGL2 it paints only the rim's base and the plain background.
//
// Cost: one full-screen fragment pass per frame, capped near 60 fps and at
// about 4 MP (device pixel ratio at most 2). The loop runs only while the
// field is on screen, the tab is visible and the exit has not finished; the
// CPU work per frame is a few moon positions and one rim repaint.
export function startSpaceMountingField(
  els: FieldElements,
): SpaceMountingField {
  const { root, canvas, well, rim, halo, flash } = els
  const reduce = matchMedia('(prefers-reduced-motion: reduce)').matches
  const p3 = matchMedia('(color-gamut: p3)').matches
  const p3css = p3 && CSS.supports('color', 'color(display-p3 1 0 0)')
  rim.style.background = RIM_BASE_CSS
  halo.style.background = RIM_BASE_CSS
  const fadeIn = root.animate([{ opacity: 0 }, { opacity: 1 }], {
    duration: reduce ? 0 : 250,
    easing: 'ease-out',
    fill: 'forwards',
  })

  const gl = canvas.getContext('webgl2', {
    antialias: false,
    alpha: true,
    premultipliedAlpha: true,
    powerPreference: 'low-power',
  })
  const prog = gl ? link(gl) : null
  let disposed = false
  if (!gl || !prog) {
    return {
      exit: () => Promise.resolve(),
      dispose() {
        disposed = true
        fadeIn.cancel()
      },
    }
  }
  // drawingBufferStorage (float16 drawing buffers) is newer than the DOM
  // typings; it is present where HDR canvases are supported. An RGBA16F
  // drawing buffer requires a float color-buffer extension to be enabled
  // first; without it the call raises INVALID_ENUM (logged, not thrown), so
  // enabling one is part of the capability check.
  const glx = gl as WebGL2RenderingContext & {
    drawingBufferStorage?: (format: number, w: number, h: number) => void
    drawingBufferFormat?: number
  }
  const hdrOk =
    matchMedia('(dynamic-range: high)').matches &&
    typeof glx.drawingBufferStorage === 'function' &&
    !!(
      gl.getExtension('EXT_color_buffer_float') ||
      gl.getExtension('EXT_color_buffer_half_float')
    )
  if (p3 && 'drawingBufferColorSpace' in gl) {
    gl.drawingBufferColorSpace = 'display-p3'
  }
  const U = uniforms(gl, prog)

  let W = 0
  let H = 0
  let maxRho = 0
  let rings: number[] = []
  let waveBase: [number, number, number][] = []
  let mu = 0
  let moons: Moon[] = []
  let started = false
  let lastT = 0
  const WA = new Float32Array(FIELD_MAX_RINGS * 3)
  const LA = new Float32Array(FIELD_MAX_LIGHTS * 4)
  const CA = new Float32Array(FIELD_MAX_LIGHTS * 4)

  // build lays out a new field for the canvas size: rings growing from the
  // well, one shared waveform with a random phase, and the GL buffer.
  function build() {
    const rect = canvas.getBoundingClientRect()
    W = rect.width
    H = rect.height
    if (!W || !H || !gl) return
    maxRho = Math.min(W * SPAN, (H * 0.5) / RATIO)
    rings = []
    for (
      let r = Math.max(80, 66 / RATIO);
      r < maxRho * 0.9 && rings.length < FIELD_MAX_RINGS;
      r *= GROW + Math.random() * 0.05
    ) {
      rings.push(r)
    }
    // Rings deform together, as if from one disturbance: one lobe count
    // (WAVE_LEN long at the middle ring) and phase, the amplitude damped
    // outward, a few percent of jitter per ring.
    const rMid = rings[Math.floor(rings.length / 2)] || 1
    const lobes = Math.max(3, Math.round((TAU * rMid) / WAVE_LEN))
    const ph0 = Math.random() * TAU
    waveBase = rings.map((R) => [
      WAVE_AMP *
        0.85 *
        Math.exp(-(R - rings[0]) / WAVE_DAMP) *
        (0.94 + 0.12 * Math.random()),
      lobes,
      ph0,
    ])
    mu = (TAU / PERIOD0) ** 2 * (rings[0] || 1) ** 3
    moons = []
    started = false
    const dpr = Math.min(devicePixelRatio || 1, 2, Math.sqrt(4e6 / (W * H)))
    canvas.width = Math.round(W * dpr)
    canvas.height = Math.round(H * dpr)
    let hdr = false
    if (hdrOk) {
      try {
        glx.drawingBufferStorage?.(gl.RGBA16F, canvas.width, canvas.height)
        hdr = glx.drawingBufferFormat === gl.RGBA16F
      } catch {
        hdr = false
      }
    }
    const dw = gl.drawingBufferWidth
    const dh = gl.drawingBufferHeight
    gl.viewport(0, 0, dw, dh)
    gl.uniform2f(U.uRes, dw, dh)
    gl.uniform1f(U.uDpr, dw / W)
    gl.uniform1f(U.uMaxRho, maxRho)
    gl.uniform1i(U.uRingN, rings.length)
    const ra = new Float32Array(FIELD_MAX_RINGS)
    ra.set(rings)
    gl.uniform1fv(U.uRing, ra)
    gl.uniform3f(U.uOut, p3 ? 1 : 0, hdr ? HDR_HEAD : 1, p3 ? P3_SAT : 1)
  }

  // spawn puts three or four moons on distinct rings, spread evenly round
  // the field and lit within 0.24 s of each other.
  function spawn(t: number) {
    const n = Math.min(3 + Math.floor(Math.random() * 2), rings.length)
    const order = [...rings.keys()].sort(() => Math.random() - 0.5).slice(0, n)
    const th0 = Math.random() * TAU
    order.forEach((ring, i) =>
      moons.push({
        ring,
        th: th0 + (i * TAU) / n + (Math.random() - 0.5) * 0.7,
        // A still frame shows the moons fully lit.
        born: reduce ? t - 1 : t + i * (0.24 / n),
        col: COLORS[i % COLORS.length],
        hist: [],
      }),
    )
  }

  // waveTick sets each ring's live waveform: the swell reaches ring i
  // (R - R0) / WAVE_SPEED s after the inner ring and the phase drifts. The
  // moons read the same values, so they stay in their grooves.
  function waveTick(t: number) {
    for (let i = 0; i < waveBase.length; i++) {
      const b = waveBase[i]
      const lag = (rings[i] - rings[0]) / WAVE_SPEED
      WA[i * 3] =
        b[0] *
        (1 - WAVE_MOD + WAVE_MOD * Math.sin((TAU * (t - lag)) / WAVE_PERIOD))
      WA[i * 3 + 1] = b[1]
      WA[i * 3 + 2] = b[2] + WAVE_DRIFT * t
    }
    gl?.uniform3fv(U.uWave, WA)
  }

  const fadeRho = (r: number) => {
    const f = Math.max(0, 1 - (r / maxRho) ** 6)
    return f * f * (3 - 2 * f)
  }

  // paintRim lights the rim and halo toward each moon, weighted by the
  // moon's intensity and distance.
  function paintRim(
    t: number,
    glows: { x: number; y: number; I: number; col: RGB }[],
  ) {
    const breath = 0.85 + 0.15 * Math.sin((t * TAU) / BREATH)
    const layers: string[] = []
    for (const g of glows) {
      const d = Math.hypot(g.x, g.y) || 1
      const w = Math.min(1.25, g.I * (rings[0] / d) ** RIM_FALL) * breath
      if (w < 0.02) continue
      const ux = g.x / d
      const uy = g.y / d
      const k = Math.max(Math.abs(ux), Math.abs(uy))
      const X = (50 + (50 * ux) / k).toFixed(1)
      const Y = (50 + (50 * uy) / k).toFixed(1)
      const a = Math.min(0.95, w * RIM_GAIN).toFixed(3)
      const R = Math.round(RIM_R0 + RIM_R1 * Math.min(1, w))
      layers.push(
        `radial-gradient(circle at ${X}% ${Y}%, ${cssColor(g.col, Number(a), p3css)}, transparent ${R}%)`,
      )
    }
    layers.push(RIM_BASE_CSS)
    const bg = layers.join(',')
    rim.style.background = bg
    halo.style.background = bg
  }

  let raf = 0
  let lastDraw = -1e9
  let inView = true
  let exitT: number | null = null
  let exitFr: number | null = null
  let exitAnims: Animation[] = []
  let exitDone: (() => void) | null = null
  const active = () =>
    !disposed && inView && document.visibilityState === 'visible' && !!W

  function finishExit() {
    const done = exitDone
    exitDone = null
    exitT = null
    if (done) done()
  }

  function frame(ms: number) {
    raf = 0
    if (!gl || !active()) return
    const exiting = !!exitDone
    if (!reduce || exiting) raf = requestAnimationFrame(frame)
    // The motion is slow, so frames are capped near 60 fps; the exit is not.
    if (started && !exiting && ms - lastDraw < 15) return
    lastDraw = ms
    const t = ms / 1000
    let dt = Math.min(0.05, started ? t - lastT : 0)
    lastT = t
    let e = -1
    if (exiting) {
      if (exitT === null) startExit(t)
      e = Math.min(1, (t - (exitT ?? t)) / EXIT_S)
      if (e >= 1) {
        cancelAnimationFrame(raf)
        raf = 0
        finishExit()
        return
      }
      dt *= 1 + EXIT_SPOOL * e * e
      // The crest leads the opening by 42 px, so it starts under the logo
      // and ends past the corners.
      const end = Math.hypot(W, H) / 2 / RATIO + 40
      const fr = -60 + (end + 90) * smooth(0, 1, e)
      gl.uniform3f(U.uExit, fr, smooth(0, 0.12, e), 1)
      gl.uniform1f(U.uExitBlur, exitFr === null ? 0 : Math.abs(fr - exitFr))
      exitFr = fr
    } else {
      gl.uniform3f(U.uExit, 0, 0, 0)
    }
    if (!started) {
      started = true
      spawn(t)
    }
    const motion = reduce ? 0 : 1
    waveTick(t * motion)
    let n = 0
    const glows: { x: number; y: number; I: number; col: RGB }[] = []
    for (const m of moons) {
      const R = rings[m.ring]
      m.th += Math.sqrt(mu / (R * R * R)) * dt * motion
      const r =
        R +
        WA[m.ring * 3] *
          Math.sin(WA[m.ring * 3 + 1] * m.th + WA[m.ring * 3 + 2])
      const ex = r * Math.cos(m.th)
      const ey = r * RATIO * Math.sin(m.th)
      const x = ex * COS_T - ey * SIN_T
      const y = ex * SIN_T + ey * COS_T
      m.hist.push([t, x, y])
      while (m.hist.length && t - m.hist[0][0] > 0.4) m.hist.shift()
      const life = Math.min(1, Math.max(0, (t - m.born) / 0.25))
      // The far side of the tilted plane reads slightly dimmer.
      const I = life * (0.78 + 0.22 * (0.5 + 0.5 * Math.sin(m.th))) * fadeRho(r)
      const put = (px: number, py: number, k: number, core: number) => {
        if (n >= FIELD_MAX_LIGHTS) return
        const o = n++ * 4
        LA[o] = px
        LA[o + 1] = py
        LA[o + 2] = I * k
        LA[o + 3] = Z_ORBIT
        CA[o] = m.col[0]
        CA[o + 1] = m.col[1]
        CA[o + 2] = m.col[2]
        CA[o + 3] = core
      }
      put(x, y, 1, 1)
      glows.push({ x, y, I, col: m.col })
      for (const [lag, k] of TRAILS) {
        const h = m.hist.find((s) => t - s[0] <= lag) ?? m.hist[0]
        if (h) put(h[1], h[2], k, 0)
      }
    }
    // The rim stops repainting during the exit; WAAPI fades the logo.
    if (e < 0) paintRim(t, glows)
    gl.uniform1f(U.uTime, t)
    gl.uniform1i(U.uCount, n)
    gl.uniform4fv(U.uL, LA)
    gl.uniform4fv(U.uC, CA)
    gl.drawArrays(gl.TRIANGLES, 0, 3)
  }

  // startExit runs on the first exit frame so the shader and the WAAPI
  // timelines start together. The root turns transparent so the opening
  // shows the content beneath.
  function startExit(t: number) {
    exitT = t
    exitFr = null
    flash.style.background = `radial-gradient(circle, ${cssColor(PLANET[0], 0.95, p3css)}, ${cssColor(PLANET[1], 0.55, p3css)} 55%, transparent 72%)`
    const opts = { duration: EXIT_S * 1000, fill: 'forwards' as const }
    exitAnims = [
      well.animate(
        [
          { transform: 'scale(1)', opacity: 1 },
          {
            transform: 'scale(0.86)',
            opacity: 0,
            offset: 0.35,
            easing: 'ease-in',
          },
          { transform: 'scale(0.86)', opacity: 0 },
        ],
        opts,
      ),
      flash.animate(
        [
          { opacity: 0.8, offset: 0 },
          { opacity: 0, offset: 0.3 },
          { opacity: 0, offset: 1 },
        ],
        opts,
      ),
    ]
    root.style.background = 'transparent'
  }

  function wake() {
    if (exitDone && !active()) {
      finishExit()
      return
    }
    if (!raf && active()) raf = requestAnimationFrame(frame)
  }

  let sizeKey = ''
  const ro = new ResizeObserver(() => {
    const r = canvas.getBoundingClientRect()
    const key = `${r.width}x${r.height}`
    if (key === sizeKey) return
    sizeKey = key
    build()
    wake()
  })
  ro.observe(canvas)
  const io = new IntersectionObserver(([entry]) => {
    inView = entry.isIntersecting
    wake()
  })
  io.observe(canvas)
  document.addEventListener('visibilitychange', wake)

  return {
    exit() {
      if (disposed || reduce) return Promise.resolve()
      return new Promise<void>((resolve) => {
        exitDone = resolve
        wake()
      })
    },
    dispose() {
      if (disposed) return
      disposed = true
      if (raf) cancelAnimationFrame(raf)
      raf = 0
      ro.disconnect()
      io.disconnect()
      document.removeEventListener('visibilitychange', wake)
      fadeIn.cancel()
      exitAnims.forEach((a) => a.cancel())
      finishExit()
      gl.getExtension('WEBGL_lose_context')?.loseContext()
    },
  }
}

// link compiles and links the field program and binds the full-screen
// triangle. It returns null if the driver rejects the shader, so the screen
// falls back to the plain background.
function link(gl: WebGL2RenderingContext): WebGLProgram | null {
  const prog = gl.createProgram()
  for (const [type, src] of [
    [gl.VERTEX_SHADER, FIELD_VS],
    [gl.FRAGMENT_SHADER, FIELD_FS],
  ] as const) {
    const s = gl.createShader(type)
    if (!s) return null
    gl.shaderSource(s, src)
    gl.compileShader(s)
    if (!gl.getShaderParameter(s, gl.COMPILE_STATUS)) {
      console.warn('space mounting field: shader', gl.getShaderInfoLog(s))
      return null
    }
    gl.attachShader(prog, s)
  }
  gl.linkProgram(prog)
  if (!gl.getProgramParameter(prog, gl.LINK_STATUS)) {
    console.warn('space mounting field: link', gl.getProgramInfoLog(prog))
    return null
  }
  gl.useProgram(prog)
  gl.bindBuffer(gl.ARRAY_BUFFER, gl.createBuffer())
  gl.bufferData(
    gl.ARRAY_BUFFER,
    new Float32Array([-1, -1, 3, -1, -1, 3]),
    gl.STATIC_DRAW,
  )
  const loc = gl.getAttribLocation(prog, 'p')
  gl.enableVertexAttribArray(loc)
  gl.vertexAttribPointer(loc, 2, gl.FLOAT, false, 0, 0)
  return prog
}

const UNIFORMS = [
  'uRes',
  'uDpr',
  'uTime',
  'uMaxRho',
  'uExitBlur',
  'uRingN',
  'uRing',
  'uWave',
  'uCount',
  'uL',
  'uC',
  'uExit',
  'uOut',
] as const

function uniforms(
  gl: WebGL2RenderingContext,
  prog: WebGLProgram,
): Record<(typeof UNIFORMS)[number], WebGLUniformLocation | null> {
  return Object.fromEntries(
    UNIFORMS.map((n) => [n, gl.getUniformLocation(prog, n)]),
  ) as Record<(typeof UNIFORMS)[number], WebGLUniformLocation | null>
}
