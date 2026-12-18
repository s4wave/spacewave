import {
  createContext,
  useCallback,
  useContext,
  useEffect,
  useLayoutEffect,
  useMemo,
  useReducer,
  useRef,
  type ReactNode,
} from 'react'

import spacewaveIcon from '@s4wave/web/images/spacewave-icon.png'
import { cn } from '@s4wave/web/style/utils.js'
import { BackButton } from '@s4wave/web/ui/BackButton.js'

import { startSpaceMountingField, type SpaceMountingField } from './field.js'

interface SpaceMountingFieldViewProps {
  // exiting starts the Iris exit; onExited fires once it has fully opened.
  exiting: boolean
  onExited: () => void
  onBack: () => void
}

// SpaceMountingFieldView is the wordless Space loading screen: the engraved
// field, the icon in its recessed well with the rim glowing toward the moons,
// and a Back button. It fills the nearest positioned ancestor. See the
// loading screen section of DESIGN.md.
export function SpaceMountingFieldView({
  exiting,
  onExited,
  onBack,
}: SpaceMountingFieldViewProps) {
  const rootRef = useRef<HTMLDivElement>(null)
  const canvasRef = useRef<HTMLCanvasElement>(null)
  const wellRef = useRef<HTMLDivElement>(null)
  const rimRef = useRef<HTMLDivElement>(null)
  const haloRef = useRef<HTMLDivElement>(null)
  const flashRef = useRef<HTMLDivElement>(null)
  const fieldRef = useRef<SpaceMountingField | null>(null)

  useEffect(() => {
    const root = rootRef.current
    const canvas = canvasRef.current
    const well = wellRef.current
    const rim = rimRef.current
    const halo = haloRef.current
    const flash = flashRef.current
    if (!root || !canvas || !well || !rim || !halo || !flash) return
    const field = startSpaceMountingField({
      root,
      canvas,
      well,
      rim,
      halo,
      flash,
    })
    fieldRef.current = field
    return () => {
      fieldRef.current = null
      field.dispose()
    }
  }, [])

  useEffect(() => {
    const field = fieldRef.current
    if (!exiting || !field) return
    let live = true
    void field.exit().then(() => {
      if (live) onExited()
    })
    return () => {
      live = false
    }
  }, [exiting, onExited])

  return (
    <div
      ref={rootRef}
      role="status"
      aria-label="Opening space"
      className={cn(
        'bg-background-primary absolute inset-0 z-30 overflow-hidden opacity-0',
        exiting && 'pointer-events-none',
      )}
    >
      <canvas
        ref={canvasRef}
        aria-hidden="true"
        className="absolute inset-0 block size-full"
      />
      <BackButton floating onClick={onBack}>
        Back
      </BackButton>
      <div
        aria-hidden="true"
        className="absolute top-1/2 left-1/2 -translate-x-1/2 -translate-y-1/2"
      >
        <div ref={wellRef} className="swm-well">
          <div className="swm-logo">
            <div ref={haloRef} className="swm-halo" />
            <div ref={rimRef} className="swm-rim" />
            <img src={spacewaveIcon} alt="" width={72} height={72} />
            <div ref={flashRef} className="swm-flash" />
          </div>
        </div>
      </div>
    </div>
  )
}

// MountingPhase is the host's overlay lifecycle: idle (no overlay), loading
// (at least one branch is loading) and exiting (all branches finished, the
// Iris is opening onto the content).
type MountingPhase = 'idle' | 'loading' | 'exiting'

interface MountingState {
  phase: MountingPhase
  // gen counts overlays; a load that starts during an exit gets a fresh one.
  gen: number
}

type MountingAction = { type: 'count'; count: number } | { type: 'exited' }

function mountingReducer(s: MountingState, a: MountingAction): MountingState {
  if (a.type === 'exited') {
    return s.phase === 'exiting' ? { ...s, phase: 'idle' } : s
  }
  if (a.count > 0) {
    if (s.phase === 'loading') return s
    return { phase: 'loading', gen: s.gen + 1 }
  }
  return s.phase === 'loading' ? { ...s, phase: 'exiting' } : s
}

interface Registration {
  back: { current: () => void }
}

interface SpaceMountingHostValue {
  register(reg: Registration): () => void
}

const SpaceMountingContext = createContext<SpaceMountingHostValue | null>(null)

// SpaceMountingHost owns the Space loading overlay for one route. Loading
// branches anywhere below it render <SpaceMounting>, which registers instead
// of drawing; the host shows one field while any branch is registered, so
// consecutive loading layers (the shared object, then the Space world) share
// one continuous field. When the last branch leaves, the content it was
// covering has already rendered beneath, and the Iris exit opens onto it.
//
// Registration runs in layout effects, so a hand-off between two loading
// branches in one commit never reaches the screen, and a branch that is
// loading on the first render shows the field in the first frame.
export function SpaceMountingHost({ children }: { children: ReactNode }) {
  const [state, dispatch] = useReducer(mountingReducer, {
    phase: 'idle',
    gen: 0,
  })
  const regs = useRef<Registration[]>([])
  const lastBack = useRef<() => void>(() => {})

  const value = useMemo<SpaceMountingHostValue>(
    () => ({
      register(reg) {
        regs.current.push(reg)
        dispatch({ type: 'count', count: regs.current.length })
        return () => {
          regs.current = regs.current.filter((r) => r !== reg)
          lastBack.current = reg.back.current
          dispatch({ type: 'count', count: regs.current.length })
        }
      },
    }),
    [],
  )
  // Back follows the most recent loading branch.
  const handleBack = useCallback(() => {
    const top = regs.current[regs.current.length - 1]
    ;(top ? top.back.current : lastBack.current)()
  }, [])
  const handleExited = useCallback(() => dispatch({ type: 'exited' }), [])

  return (
    <SpaceMountingContext.Provider value={value}>
      {children}
      {state.phase !== 'idle' ? (
        <SpaceMountingFieldView
          key={state.gen}
          exiting={state.phase === 'exiting'}
          onExited={handleExited}
          onBack={handleBack}
        />
      ) : null}
    </SpaceMountingContext.Provider>
  )
}

const noop = () => {}

// SpaceMounting marks the Space as loading at this point in the tree. Under a
// SpaceMountingHost it registers with the host and renders nothing; without
// one it draws the field itself, with no exit.
export function SpaceMounting({ onBack }: { onBack: () => void }) {
  const host = useContext(SpaceMountingContext)
  const back = useRef(onBack)
  useLayoutEffect(() => {
    back.current = onBack
  }, [onBack])
  useLayoutEffect(() => host?.register({ back }), [host])
  if (host) return null
  return (
    <SpaceMountingFieldView exiting={false} onExited={noop} onBack={onBack} />
  )
}
