import { useMemo } from 'react'
import {
  CommandFocusContext,
  CommandSurface,
} from '@s4wave/sdk/command/command.pb.js'

import { Button } from '@s4wave/web/ui/button.js'
import {
  Dialog,
  DialogContent,
  DialogDescription,
  DialogTitle,
} from '@s4wave/web/ui/dialog.js'

import { useCommands } from './command-context.js'
import {
  focusContextPlace,
  listActiveBindings,
  type ResolvedCommandBinding,
} from './KeybindingResolver.js'
import { listCommandStates } from './list-bindings.js'
import { Shortcut } from './Shortcut.js'
import { useKeybindingGraph } from './useKeybindingGraph.js'

export interface ShortcutsCheatSheetProps {
  open: boolean
  onOpenChange: (open: boolean) => void
  // focusContexts is where the person was working when they asked.
  focusContexts: readonly CommandFocusContext[]
  // onCustomize opens the keyboard shortcuts tab.
  onCustomize: () => void
}

interface CheatSheetEntry {
  commandId: string
  label: string
  bindings: ResolvedCommandBinding[]
}

interface CheatSheetGroup {
  context: CommandFocusContext
  entries: CheatSheetEntry[]
}

function groupBindings(bindings: ResolvedCommandBinding[]): CheatSheetGroup[] {
  const groups: CheatSheetGroup[] = []
  for (const binding of bindings) {
    let group = groups.find((entry) => entry.context === binding.context)
    if (!group) {
      group = { context: binding.context, entries: [] }
      groups.push(group)
    }
    let entry = group.entries.find(
      (candidate) => candidate.commandId === binding.commandId,
    )
    if (!entry) {
      entry = {
        commandId: binding.commandId,
        label: binding.label,
        bindings: [],
      }
      group.entries.push(entry)
    }
    entry.bindings.push(binding)
  }
  for (const group of groups) {
    group.entries.sort((a, b) => a.label.localeCompare(b.label))
  }
  return groups
}

/**
 * ShortcutsCheatSheet lists the shortcuts that work where the person was
 * just working, the most specific place first. It is read-only: changing a
 * shortcut happens in the keyboard shortcuts tab it links to.
 */
export function ShortcutsCheatSheet({
  open,
  onOpenChange,
  focusContexts,
  onCustomize,
}: ShortcutsCheatSheetProps) {
  const commands = useCommands()
  const allCommands = useMemo(() => {
    if (!focusContexts.includes(CommandFocusContext.LIST)) return commands
    const existing = new Set(
      commands
        .map((state) => state.command?.commandId)
        .filter((id): id is string => Boolean(id)),
    )
    const listCommands = listCommandStates().filter(
      (state) =>
        Boolean(state.command?.commandId) &&
        !existing.has(state.command!.commandId!),
    )
    return listCommands.length === 0 ? commands : [...commands, ...listCommands]
  }, [commands, focusContexts])
  const graph = useKeybindingGraph(allCommands, { surface: CommandSurface.WEB })
  const groups = useMemo(
    () => (open ? groupBindings(listActiveBindings(graph, focusContexts)) : []),
    [open, graph, focusContexts],
  )
  return (
    <Dialog open={open} onOpenChange={onOpenChange}>
      <DialogContent
        variant="compact"
        className="flex max-h-dvh flex-col sm:max-w-2xl"
      >
        <div className="border-foreground/10 flex flex-col gap-1 border-b px-5 py-4 pr-12">
          <DialogTitle>Keyboard shortcuts</DialogTitle>
          <DialogDescription variant="editor">
            What works where you are right now.
          </DialogDescription>
        </div>
        <div className="max-h-128 min-h-0 flex-1 overflow-y-auto px-5 py-4">
          {groups.length === 0 && (
            <p className="text-foreground-alt text-sm">
              No shortcuts work here yet.
            </p>
          )}
          <div className="flex flex-col gap-5">
            {groups.map((group) => (
              <section key={group.context}>
                <h3 className="text-foreground-alt pb-1 text-xs font-semibold">
                  {focusContextPlace(group.context)}
                </h3>
                <ul className="gap-x-8 sm:columns-2">
                  {group.entries.map((entry) => (
                    <li
                      key={entry.commandId}
                      className="border-foreground/6 flex min-h-8 break-inside-avoid items-center justify-between gap-3 border-b py-1"
                    >
                      <span className="max-w-3/5 shrink-0 text-sm">
                        {entry.label}
                      </span>
                      <span className="flex flex-wrap items-center justify-end gap-1.5">
                        {entry.bindings.map((binding) => (
                          <Shortcut
                            key={binding.bindingId}
                            steps={binding.steps}
                            platform={graph.platform}
                          />
                        ))}
                      </span>
                    </li>
                  ))}
                </ul>
              </section>
            ))}
          </div>
        </div>
        <div className="border-foreground/10 flex justify-end border-t px-5 py-3">
          <Button variant="outline" size="sm" onClick={onCustomize}>
            Customize shortcuts
          </Button>
        </div>
      </DialogContent>
    </Dialog>
  )
}
