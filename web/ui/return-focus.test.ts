import { afterEach, describe, expect, it } from 'vitest'

import {
  isReturningFocus,
  openerPath,
  returnFocus,
  setOpener,
} from './return-focus.js'

// add appends an element to the page, or to parent.
function add(tag: string, parent: Element = document.body): HTMLElement {
  const element = document.createElement(tag)
  parent.append(element)
  return element
}

// close removes a dialog and reports the event Radix sends it afterwards.
function close(content: Element): Event {
  content.remove()
  const event = new Event('close', { cancelable: true })
  content.addEventListener('close', returnFocus, { once: true })
  content.dispatchEvent(event)
  return event
}

describe('returnFocus', () => {
  afterEach(() => document.body.replaceChildren())

  it('keeps Radix from moving focus again', () => {
    const opener = add('button')
    const content = add('div')
    setOpener(content, openerPath(opener))
    const event = close(content)
    expect(document.activeElement).toBe(opener)
    expect(event.defaultPrevented).toBe(true)
  })

  it('leaves the event to Radix when nothing can take focus', () => {
    expect(close(add('div')).defaultPrevented).toBe(false)
  })

  it('keeps Radix from taking focus back from something else', () => {
    const opener = add('button')
    const other = add('button')
    const content = add('div')
    setOpener(content, openerPath(opener))
    other.focus()
    const event = close(content)
    expect(document.activeElement).toBe(other)
    expect(event.defaultPrevented).toBe(true)
  })

  it('stops returning focus when a focus handler throws', () => {
    const opener = add('button')
    const content = add('div')
    setOpener(content, openerPath(opener))
    let during = false
    opener.focus = () => {
      during = isReturningFocus()
      throw new Error('focus handler failed')
    }
    let failure: unknown
    content.addEventListener('close', (event) => {
      try {
        returnFocus(event)
      } catch (error) {
        failure = error
      }
    })
    content.remove()
    content.dispatchEvent(new Event('close', { cancelable: true }))
    expect(failure).toBeInstanceOf(Error)
    expect(during).toBe(true)
    expect(isReturningFocus()).toBe(false)
  })
})

describe('openerPath', () => {
  afterEach(() => document.body.replaceChildren())

  it('climbs past a menu that a heading inside it labels', () => {
    const menu = add('div', add('section'))
    menu.setAttribute('role', 'menu')
    menu.setAttribute('aria-labelledby', 'heading')
    add('h2', menu).id = 'heading'
    const item = add('button', menu)
    expect(openerPath(item)).toEqual([item, menu, menu.parentElement])
  })
})
