export interface PanelSize {
  width: number
  height: number
  measured: boolean
}

interface ElementScale {
  x: number
  y: number
}

const identityScale: ElementScale = { x: 1, y: 1 }

export function measurePanelSize(
  el: Element,
  observedRect?: DOMRectReadOnly,
): PanelSize {
  const rect = el.getBoundingClientRect()
  const scale = getCumulativeTransformScale(el)
  const rectWidth = scale.x ? rect.width / scale.x : rect.width
  const rectHeight = scale.y ? rect.height / scale.y : rect.height
  const htmlEl = el instanceof HTMLElement ? el : null

  return {
    width: Math.max(
      observedRect?.width ?? 0,
      htmlEl?.clientWidth ?? 0,
      htmlEl?.offsetWidth ?? 0,
      rectWidth,
    ),
    height: Math.max(
      observedRect?.height ?? 0,
      htmlEl?.clientHeight ?? 0,
      htmlEl?.offsetHeight ?? 0,
      rectHeight,
    ),
    measured: true,
  }
}

function getCumulativeTransformScale(el: Element): ElementScale {
  const scale = getElementTransformScale(el)
  if (!el.parentElement) {
    return scale
  }
  const parentScale = getCumulativeTransformScale(el.parentElement)
  return {
    x: scale.x * parentScale.x,
    y: scale.y * parentScale.y,
  }
}

function getElementTransformScale(el: Element): ElementScale {
  const transform = getComputedStyle(el).transform
  if (!transform || transform === 'none') return identityScale
  const parsed = parseTransformScale(transform)
  if (parsed) return parsed
  if (typeof DOMMatrixReadOnly !== 'undefined') {
    const matrix = new DOMMatrixReadOnly(transform)
    return {
      x: Math.hypot(matrix.a, matrix.b),
      y: Math.hypot(matrix.c, matrix.d),
    }
  }
  return identityScale
}

function parseTransformScale(transform: string): ElementScale | null {
  const scaleMatch = transform.match(
    /^scale\(([^,\s)]+)(?:[,\s]+([^,\s)]+))?\)$/,
  )
  if (scaleMatch) {
    const x = Number(scaleMatch[1])
    const y = Number(scaleMatch[2] ?? scaleMatch[1])
    return {
      x: Number.isFinite(x) ? x : 1,
      y: Number.isFinite(y) ? y : 1,
    }
  }

  const matrixMatch = transform.match(/^matrix\((.+)\)$/)
  if (matrixMatch) {
    const values = matrixMatch[1].split(',').map((v) => Number(v.trim()))
    if (values.length === 6) {
      return {
        x: Math.hypot(values[0], values[1]),
        y: Math.hypot(values[2], values[3]),
      }
    }
  }

  const matrix3dMatch = transform.match(/^matrix3d\((.+)\)$/)
  if (matrix3dMatch) {
    const values = matrix3dMatch[1].split(',').map((v) => Number(v.trim()))
    if (values.length === 16) {
      return {
        x: Math.hypot(values[0], values[1], values[2]),
        y: Math.hypot(values[4], values[5], values[6]),
      }
    }
  }

  return null
}
