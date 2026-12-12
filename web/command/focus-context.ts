import { createContext, use, useMemo } from 'react'
import { CommandFocusContext } from '@s4wave/sdk/command/command.pb.js'

const focusContextAttribute = 'data-command-focus-context'
const rootFocusContextStack: CommandFocusContext[] = [
  CommandFocusContext.GLOBAL,
]

// FocusContextStackContext carries the active command focus context stack.
export const FocusContextStackContext = createContext<
  readonly CommandFocusContext[]
>(rootFocusContextStack)

// useFocusContextStack returns the current command focus context stack.
export function useFocusContextStack(): readonly CommandFocusContext[] {
  return use(FocusContextStackContext)
}

// useFocusContextResolver returns a resolver that merges DOM focus contexts with the current stack.
export function useFocusContextResolver(): (
  target: EventTarget | null,
) => readonly CommandFocusContext[] {
  const baseStack = useFocusContextStack()
  return useMemo(
    () => (target: EventTarget | null) =>
      resolveFocusContextsForTarget(target, baseStack),
    [baseStack],
  )
}

// resolveFocusContextsForTarget resolves the effective command focus contexts for a DOM target.
export function resolveFocusContextsForTarget(
  target: EventTarget | null,
  baseStack: readonly CommandFocusContext[] = rootFocusContextStack,
): readonly CommandFocusContext[] {
  const stack = [...normalizeFocusContextStack(baseStack)]
  if (target instanceof HTMLElement) {
    for (const context of readDomFocusContexts(target)) {
      appendFocusContextInPlace(stack, context)
    }
    if (
      isTextInputTarget(target) &&
      !stack.includes(CommandFocusContext.EDITOR)
    ) {
      appendFocusContextInPlace(stack, CommandFocusContext.TEXT_INPUT)
    }
  }
  return stack
}

// focusContextDomProps returns DOM data attributes marking an element with a focus context.
export function focusContextDomProps(focusContext: CommandFocusContext): {
  [focusContextAttribute]: string
} {
  return { [focusContextAttribute]: String(focusContext) }
}

// appendFocusContext appends a focus context to a normalized copy of stack.
export function appendFocusContext(
  stack: readonly CommandFocusContext[],
  focusContext: CommandFocusContext | undefined,
): readonly CommandFocusContext[] {
  const next = [...normalizeFocusContextStack(stack)]
  appendFocusContextInPlace(next, focusContext)
  return next
}

function appendFocusContextInPlace(
  stack: CommandFocusContext[],
  focusContext: CommandFocusContext | undefined,
): void {
  if (
    focusContext == null ||
    focusContext === CommandFocusContext.UNSPECIFIED ||
    stack.includes(focusContext)
  ) {
    return
  }
  stack.push(focusContext)
}

function normalizeFocusContextStack(
  stack: readonly CommandFocusContext[],
): readonly CommandFocusContext[] {
  const normalized: CommandFocusContext[] = []
  appendFocusContextInPlace(normalized, CommandFocusContext.GLOBAL)
  for (const context of stack) appendFocusContextInPlace(normalized, context)
  return normalized
}

function readDomFocusContexts(target: HTMLElement): CommandFocusContext[] {
  const contexts: CommandFocusContext[] = []
  let node: HTMLElement | null = target
  while (node) {
    const raw = node.getAttribute(focusContextAttribute)
    if (raw != null) {
      const context = Number(raw)
      if (Number.isFinite(context)) contexts.unshift(context)
    }
    node = node.parentElement
  }
  return contexts
}

function isTextInputTarget(target: HTMLElement): boolean {
  return (
    target.tagName === 'INPUT' ||
    target.tagName === 'TEXTAREA' ||
    target.isContentEditable
  )
}
