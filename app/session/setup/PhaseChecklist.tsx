import { TaskRows, type TaskStatus } from '@s4wave/web/ui/TaskRows.js'
import { cn } from '@s4wave/web/style/utils.js'

export interface PhaseChecklistItem {
  label: string
  done: boolean
  active?: boolean
}

export interface PhaseChecklistProps {
  phases: PhaseChecklistItem[]
  className?: string
}

// phaseStatus is where a setup phase stands as a task: done, running while
// it is the active one, and waiting otherwise.
function phaseStatus({ done, active }: PhaseChecklistItem): TaskStatus {
  if (done) return 'done'
  return active ? 'running' : 'pending'
}

// PhaseChecklist renders an ordered list of setup phases as TaskRows: each
// phase's number turns while it runs and becomes a check once it is done.
// Labels are unique within a list and key their rows.
export function PhaseChecklist({ phases, className }: PhaseChecklistProps) {
  return (
    <div className={cn('px-2 text-sm', className)}>
      <TaskRows
        rows={phases.map((phase) => ({
          key: phase.label,
          label: phase.label,
          status: phaseStatus(phase),
        }))}
      />
    </div>
  )
}
