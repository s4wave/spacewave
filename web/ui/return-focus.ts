// openers holds where focus can go when each dialog closes, best first.
const openers = new WeakMap<Element, Element[]>()

// returning is set while returnFocus moves focus.
let returning = false

// isReturningFocus reports whether a closing dialog is giving focus back, so
// that a tooltip does not open on a button the person did not go to.
export function isReturningFocus(): boolean {
  return returning
}

// setOpener records the openerPath of what had focus before the dialog took it.
export function setOpener(content: Element, path: Element[]) {
  openers.set(content, path)
}

/**
 * openerPath lists where focus can return to once a dialog opened from element
 * closes, best first. A list may replace its rows while the dialog is open, so
 * an element's ancestors stand in for it. A menu leaves the page once it
 * closes, so what opened the menu stands in for the menu. Call it while the
 * menu is still on the page, since a nested menu's trigger leaves with it. The
 * path ends at a dialog, whose own opener stands in for it.
 */
export function openerPath(element: Element): Element[] {
  const path: Element[] = []
  let at: Element | null = element
  while (at && at !== document.body && at !== document.documentElement) {
    path.push(at)
    const role = at.getAttribute('role')
    if (role === 'dialog') break
    const trigger: Element | null =
      role === 'menu'
        ? document.getElementById(at.getAttribute('aria-labelledby') ?? '')
        : null
    // A heading inside the menu may label it instead of a trigger.
    at = trigger && !at.contains(trigger) ? trigger : at.parentElement
  }
  return path
}

/**
 * returnFocus gives focus back when a dialog closes. Radix does this only for
 * a dialog with its own trigger, and most of ours open from a command. Pass it
 * the dialog's onCloseAutoFocus event.
 */
export function returnFocus(event: Event) {
  if (event.defaultPrevented || !(event.currentTarget instanceof Element)) {
    return
  }
  const targets = returnTargets(event.currentTarget)
  const active = document.activeElement
  if (!active || active === document.body) {
    returning = true
    try {
      for (const target of targets) {
        if (target instanceof HTMLElement) target.focus({ preventScroll: true })
        if (document.activeElement === target) {
          // Radix would focus the dialog's trigger next.
          event.preventDefault()
          break
        }
      }
    } finally {
      returning = false
    }
    return
  }
  // Something else has focus, so leave it there. When that is a dialog opened
  // from this one, it has nowhere to return to, so it takes this one's opener.
  event.preventDefault()
  const next = active.closest('[role=dialog]')
  if (next && !returnTargets(next).length) openers.set(next, targets)
}

// returnTargets lists the places on the dialog's path that are still on the page.
function returnTargets(content: Element): Element[] {
  return (openers.get(content) ?? []).filter((target) => target.isConnected)
}
