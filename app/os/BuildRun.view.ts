// The Build view from the writer's side: the saved draft, a plan, a run
// from start to its verified outputs, the output tree shown, and its
// copy. The names match phaseLabel in build-run.ts.

type Run = {
  dirty: boolean
  saving: boolean
  run: string
  verified: boolean
  fresh: boolean
  req: string
  promo: string
  art: string
  pa: string
}

/** title names the Build view's chart. */
export const title = 'OS Editor Build view: plan, start, verify, copy'

const requests: Record<string, string> = {
  plan: 'Planning build',
  start: 'Starting build',
  cancel: 'Canceling build',
}

const runs: Record<string, string> = {
  none: 'Not built',
  running: 'Building',
  verifying: 'Verifying outputs',
  failed: 'Build failed',
  canceled: 'Build canceled',
  denied: 'Build denied',
  lost: 'Worker lost',
  stale: 'Build stale',
}

/**
 * state names what the writer sees. Unsaved edits lead, then the press in
 * flight, then the run's phase.
 */
export const state = (v: Run) => {
  if (v.saving) return 'Saving'
  if (v.dirty) return 'Unsaved edits'
  if (requests[v.req]) return requests[v.req]
  if (v.run === 'planned') return v.fresh ? 'Build planned' : 'Plan outdated'
  if (v.run === 'succeeded') {
    if (!v.verified) return 'Verifying outputs'
    const tree = v.art === 'role' ? 'role output' : 'images'
    if (v.promo === 'promoted')
      return v.art === 'role' ? 'Role output copied' : 'Images copied'
    if (v.promo === 'promoting') return `Copying ${tree}`
    return v.art === 'role'
      ? 'Build succeeded, role output shown'
      : 'Build succeeded'
  }
  return runs[v.run] ?? v.run
}

const pressed: Record<string, string> = {
  EditDraft: 'edits',
  SaveDraft: 'Save',
  Plan: 'Plan build',
  Start: 'Start build',
  Cancel: 'Cancel build',
  Promote: 'Copy',
  ChooseArtifact: 'Choose output',
}

/** step labels an arrow with the press or event behind it. */
export const step = (action: string, from: Run, to: Run) => {
  if (state(from) === state(to)) return null
  if (action === 'SaveSettle') return to.dirty ? 'refused' : 'saved'
  if (action === 'PlanAnswer')
    return to.run === 'planned' && to.fresh ? 'planned' : 'refused'
  if (action === 'StartAnswer')
    return to.run === 'running' ? 'started' : 'answered'
  if (action === 'CancelAnswer') return 'answered'
  if (action === 'Watch')
    return to.run === from.run ? 'verified' : `run ${to.run}`
  if (action === 'PromoteAnswer') return `copy ${to.promo}`
  return pressed[action] ?? null
}
