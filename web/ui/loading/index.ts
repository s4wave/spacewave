// The exports form a unified loading primitive family. Adapters in
// app/loading/status/* produce LoadingView values. The primitives here consume
// them. DESIGN.md "Loading Card" and "Viewer Status" state how they look, and
// /debug/ui/loading renders each in every state.

export { LoadingCard } from './LoadingCard.js'
export { LoadingInline, type LoadingInlineTone } from './LoadingInline.js'
export { LoadingScreen } from './LoadingScreen.js'
export { LoadingWave } from './LoadingWave.js'
export { LOADING_SCREEN_CSS } from './loading-screen-style.js'
export { ProgressBar } from './ProgressBar.js'
export { Spinner, type SpinnerSize } from './Spinner.js'
export { useReducedMotion } from './useReducedMotion.js'
export type { LoadingRate, LoadingState, LoadingView } from './types.js'
