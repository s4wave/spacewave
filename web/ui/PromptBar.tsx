// Adapted from Beautiful UI's PromptBar
// (https://www.beautifului.dev/#prompt-bar).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { useId, useState, type KeyboardEvent, type ReactNode } from 'react'
import { LuArrowUp, LuLoaderCircle, LuSquare } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'

import { Press } from '@s4wave/web/ui/Press.js'

// spin marks a press whose action is in flight.
const spin = (
  <LuLoaderCircle aria-hidden className="size-3.5 motion-safe:animate-spin" />
)

/**
 * PromptItem is one row of a menu: a source an @ word names or a command a
 * / word runs. name is what the pick writes after its sigil.
 */
export type PromptItem = {
  key: string
  name: string
  detail?: string
  icon?: ReactNode
}

// Word is the draft's last @ or / word: which menu it opens, what it
// matches, and where it starts in the draft.
type Word = { menu: 'sources' | 'commands'; query: string; start: number }

// lastWord finds the @ or / word the draft ends in, if any.
function lastWord(draft: string): Word | null {
  const m = /(^|\s)([@/])([\w.-]*)$/.exec(draft)
  if (!m) return null
  return {
    menu: m[2] === '@' ? 'sources' : 'commands',
    query: m[3].toLowerCase(),
    start: m.index + m[1].length,
  }
}

// matches is a menu's rows for a word: sources whose name holds it and
// commands whose name starts with it.
function matches(word: Word, items: PromptItem[]): PromptItem[] {
  return items.filter((item) => {
    const name = item.name.toLowerCase()
    return word.menu === 'sources'
      ? name.includes(word.query)
      : name.startsWith(word.query)
  })
}

/**
 * PromptBar is a message field over a row of presses: the footer, such as
 * the session's model, then Stop while a reply runs and Send. An @ word
 * opens a menu of sources and a / word a menu of commands; arrows move the
 * highlight, Enter or Tab picks, and Escape closes the menu. Otherwise Enter
 * sends and Shift+Enter starts a new line.
 *
 * The caller owns the draft, the send and the run, and says what each
 * press may do; the bar owns only its menu, which it derives from the
 * draft's last word so it never outlives the word (PromptBar.tla).
 */
export function PromptBar({
  draft,
  onDraft,
  onSend,
  onStop,
  canType = true,
  canSend,
  sending,
  running,
  stopping,
  canStop = true,
  placeholder,
  label = 'Message',
  sendHint = 'Send (Enter)',
  stopHint = 'Stop the reply in progress',
  sources = [],
  commands = [],
  footer,
  alert,
}: {
  draft: string
  onDraft: (text: string) => void
  onSend: () => void
  onStop?: () => void
  canType?: boolean
  canSend: boolean
  sending?: boolean
  running?: boolean
  stopping?: boolean
  canStop?: boolean
  placeholder?: string
  label?: string
  sendHint?: string
  stopHint?: string
  sources?: PromptItem[]
  commands?: PromptItem[]
  footer?: ReactNode
  alert?: string
}) {
  const { menu, menuId, rows, active, setActive, pick, onMenuKey } =
    usePromptMenu(draft, canType, sources, commands, onDraft)
  const combo = sources.length > 0 || commands.length > 0

  // onKeyDown gives the open menu its keys, then sends on Enter. Enter never
  // adds a line: a draft that cannot be sent yet stays as written.
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    // A key that confirms an IME candidate belongs to the composition. Safari
    // ends the composition before that keydown and marks it with code 229.
    if (e.nativeEvent.isComposing || e.keyCode === 229 || onMenuKey(e)) return
    if (e.key === 'Enter' && !e.shiftKey && !e.altKey) {
      e.preventDefault()
      if (canSend && !e.repeat) onSend()
    }
  }

  // Stop leads while a reply runs with nothing written; otherwise Send.
  const stopFirst = running && draft.trim() === ''

  return (
    <form
      className="w-full min-w-0"
      onSubmit={(e) => {
        e.preventDefault()
        if (canSend) onSend()
      }}
    >
      <div className="relative">
        {menu ? (
          <Menu
            id={menuId}
            word={menu}
            rows={rows}
            active={active}
            onHover={setActive}
            onPick={pick}
          />
        ) : null}

        <div
          className={cn(
            'bg-background-deep focus-within:border-brand/30 flex flex-col gap-2 rounded-2xl border pt-2 pr-1.5 pb-1.5 pl-3 transition-colors',
            alert ? 'border-error/40' : 'border-foreground/10',
          )}
        >
          <textarea
            aria-label={label}
            rows={1}
            value={draft}
            readOnly={!canType}
            placeholder={placeholder}
            role={combo ? 'combobox' : undefined}
            aria-autocomplete={combo ? 'list' : undefined}
            aria-expanded={combo ? menu !== null : undefined}
            aria-controls={menu ? menuId : undefined}
            aria-activedescendant={
              rows[active] ? `${menuId}-${rows[active].key}` : undefined
            }
            onChange={(e) => onDraft(e.target.value)}
            onKeyDown={onKeyDown}
            className="text-foreground placeholder:text-foreground-alt/62 block [field-sizing:content] max-h-40 min-h-6 w-full resize-none bg-transparent pr-1.5 text-sm leading-5 outline-none"
          />
          <div className="flex min-h-7 min-w-0 items-center gap-1.5">
            {/* The row clips its overflow, so it reaches into the inset to
                leave a press at its start room for its own padding. */}
            <div className="text-foreground-alt/62 -ml-1.5 min-w-0 flex-1 truncate pl-1.5 text-xs">
              {footer}
            </div>
            <Presses
              running={running}
              stopping={stopping}
              canStop={canStop}
              stopFirst={stopFirst}
              sending={sending}
              canSend={canSend}
              sendHint={sendHint}
              stopHint={stopHint}
              onStop={onStop}
            />
          </div>
        </div>
      </div>
      {alert ? (
        <p
          role="alert"
          title={alert}
          className="text-error m-0 mt-1 truncate px-3 leading-4"
        >
          {alert}
        </p>
      ) : null}
    </form>
  )
}

/**
 * usePromptMenu derives the open menu from the draft's last word and owns
 * its highlight. The highlight belongs to the draft it was moved on, and
 * Escape dismisses the menu for the draft it was pressed on, so typing
 * resets both. onMenuKey handles a key for the open menu and reports
 * whether it did.
 */
function usePromptMenu(
  draft: string,
  canType: boolean,
  sources: PromptItem[],
  commands: PromptItem[],
  onDraft: (text: string) => void,
) {
  const [highlight, setHighlight] = useState({ draft: '', index: 0 })
  const [dismissed, setDismissed] = useState<string | null>(null)
  const menuId = useId()

  // The open menu and its rows follow from the draft: none while the field
  // is locked, dismissed, or the word's menu has no items.
  const word = canType && dismissed !== draft ? lastWord(draft) : null
  const items = word?.menu === 'sources' ? sources : commands
  const menu = word && items.length > 0 ? word : null
  const rows = menu ? matches(menu, items) : []
  const active = highlight.draft === draft ? highlight.index : 0
  const setActive = (index: number) => setHighlight({ draft, index })

  // pick replaces the word with the row's name and a space.
  const pick = (item: PromptItem) => {
    if (!menu) return
    const sigil = menu.menu === 'sources' ? '@' : '/'
    onDraft(`${draft.slice(0, menu.start)}${sigil}${item.name} `)
  }

  // onMenuKey closes the menu on Escape, moves the highlight on the arrows
  // and picks on a plain Enter or Tab.
  const onMenuKey = (e: KeyboardEvent<HTMLTextAreaElement>): boolean => {
    if (!menu) return false
    if (e.key === 'Escape') {
      e.preventDefault()
      setDismissed(draft)
      return true
    }
    if (rows.length === 0) return false
    if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
      e.preventDefault()
      const step = e.key === 'ArrowDown' ? 1 : rows.length - 1
      setActive((active + step) % rows.length)
      return true
    }
    const plain = !(e.metaKey || e.ctrlKey || e.shiftKey)
    if (!plain || (e.key !== 'Enter' && e.key !== 'Tab')) return false
    e.preventDefault()
    pick(rows[active])
    return true
  }

  return { menu, menuId, rows, active, setActive, pick, onMenuKey }
}

// Menu is the open menu's rows above the field, or a line saying nothing
// matches, and a hint for its keys.
function Menu({
  id,
  word,
  rows,
  active,
  onHover,
  onPick,
}: {
  id: string
  word: Word
  rows: PromptItem[]
  active: number
  onHover: (index: number) => void
  onPick: (item: PromptItem) => void
}) {
  const sources = word.menu === 'sources'
  return (
    <div
      id={id}
      role="listbox"
      aria-label={sources ? 'Sources' : 'Commands'}
      className="bg-popover border-popover-border text-popover-foreground motion-safe:animate-in fade-in-0 zoom-in-95 slide-in-from-bottom-2 absolute inset-x-0 bottom-full z-20 mb-2 origin-bottom rounded-lg border p-1 shadow-lg"
    >
      {rows.map((item, i) => (
        <button
          key={item.key}
          id={`${id}-${item.key}`}
          type="button"
          role="option"
          tabIndex={-1}
          aria-selected={i === active}
          onMouseDown={(e) => e.preventDefault()}
          onMouseEnter={() => onHover(i)}
          onClick={() => onPick(item)}
          className={cn(
            'flex h-8 w-full min-w-0 cursor-pointer items-center gap-2.5 rounded-md px-2 text-left text-xs transition-colors',
            i === active && 'bg-foreground/6',
          )}
        >
          {item.icon ? (
            <span
              aria-hidden
              className="text-foreground-alt grid size-5 shrink-0 place-items-center [&>svg]:size-3.5"
            >
              {item.icon}
            </span>
          ) : null}
          <span className="text-foreground shrink-0 font-medium">
            {sources ? '@' : '/'}
            {item.name}
          </span>
          {item.detail ? (
            <span className="text-foreground-alt/72 min-w-0 flex-1 truncate">
              {item.detail}
            </span>
          ) : null}
        </button>
      ))}
      {rows.length === 0 ? (
        <p className="text-foreground-alt/72 m-0 flex h-8 items-center px-2 text-xs">
          No matches for “{word.query}”
        </p>
      ) : null}
      <p className="border-foreground/10 text-foreground-alt/62 m-0 mt-1 border-t px-2 pt-1.5 pb-0.5 text-xs">
        {sources ? 'Type to search sources' : 'Type to search commands'}
        {' · Esc to close'}
      </p>
    </div>
  )
}

// Presses are Stop while a reply runs and Send, which gives way to Stop
// while nothing is written.
function Presses({
  running,
  stopping,
  canStop,
  stopFirst,
  sending,
  canSend,
  sendHint,
  stopHint,
  onStop,
}: {
  running?: boolean
  stopping?: boolean
  canStop: boolean
  stopFirst?: boolean
  sending?: boolean
  canSend: boolean
  sendHint: string
  stopHint: string
  onStop?: () => void
}) {
  return (
    <>
      {running ? (
        <Press
          icon={
            stopping ? (
              spin
            ) : (
              <LuSquare aria-hidden className="size-3 fill-current" />
            )
          }
          label={stopping ? 'Stopping' : 'Stop'}
          title={stopHint}
          showLabel="never"
          primary={stopFirst}
          className="size-7 rounded-full"
          disabled={stopping || !canStop}
          onClick={onStop}
        />
      ) : null}
      {stopFirst ? null : (
        <Press
          type="submit"
          icon={sending ? spin : <LuArrowUp aria-hidden className="size-4" />}
          label={sending ? 'Sending' : 'Send'}
          title={sendHint}
          showLabel="never"
          primary
          className="size-7 rounded-full"
          disabled={!canSend}
        />
      )}
    </>
  )
}
