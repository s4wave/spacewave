import { useState } from 'react'

import {
  SymbolType,
  type SymbolEntry,
} from '@go/github.com/s4wave/spacewave/os/kconfig/kconfig.pb.js'
import { SegmentedControl } from '@s4wave/web/ui/SegmentedControl.js'
import { cn } from '@s4wave/web/style/utils.js'

import { checkValue, valueOptions } from './kconfig-symbols.js'

/** KconfigValueControlProps sets one symbol's value. */
export interface KconfigValueControlProps {
  entry: SymbolEntry
  // value is the value shown: the pending edit or the resolved value.
  value: string
  // disabled holds the control while the draft takes no edits.
  disabled: boolean
  // onChange sends a new value for the symbol.
  onChange: (value: string) => void
}

/**
 * KconfigValueControl draws the input that fits a symbol's type: a segmented
 * n/m/y for bool and tristate, a select for a choice, and a text field for
 * string, int and hex that sends its value on Enter or when it loses focus,
 * once its form is valid.
 */
export function KconfigValueControl({
  entry,
  value,
  disabled,
  onChange,
}: KconfigValueControlProps) {
  const name = entry.name ?? ''
  const options = valueOptions(entry)

  // A bool or tristate takes one of the values its dependencies allow.
  if (entry.type === SymbolType.BOOL || entry.type === SymbolType.TRISTATE) {
    return (
      <SegmentedControl
        label={`${name} value`}
        options={options.map((v) => ({ value: v, label: v }))}
        value={options.includes(value) ? value : null}
        disabled={disabled}
        onChange={onChange}
        className="w-full"
      />
    )
  }

  // A choice picks one member symbol.
  if (entry.type === SymbolType.CHOICE) {
    return (
      <select
        aria-label={`${name} value`}
        value={value}
        disabled={disabled}
        onChange={(e) => onChange(e.target.value)}
        className="focus-ring border-foreground/10 bg-background-dark/40 h-7 w-full min-w-0 rounded border px-2 text-xs disabled:opacity-50"
      >
        {!options.includes(value) && (
          <option value={value}>{value || 'None'}</option>
        )}
        {options.map((v) => (
          <option key={v} value={v}>
            {v}
          </option>
        ))}
      </select>
    )
  }

  // Strings and numbers take typed text.
  return (
    <KconfigTextValue
      key={`${name}:${value}`}
      entry={entry}
      value={value}
      disabled={disabled}
      onChange={onChange}
    />
  )
}

// KconfigTextValue holds the typed text until it is sent. Its key resets the
// text whenever the shown value changes.
function KconfigTextValue({
  entry,
  value,
  disabled,
  onChange,
}: KconfigValueControlProps) {
  const [text, setText] = useState(value)
  const error = text === value ? null : checkValue(entry, text)
  const name = entry.name ?? ''

  // Send the text when it changed and its form is valid.
  function commit() {
    if (text === value || error) return
    onChange(text)
  }

  return (
    <div className="flex min-w-0 flex-col gap-1">
      <input
        type="text"
        aria-label={`${name} value`}
        aria-invalid={!!error}
        value={text}
        disabled={disabled}
        spellCheck={false}
        onChange={(e) => setText(e.target.value)}
        onBlur={commit}
        onKeyDown={(e) => {
          if (e.key === 'Enter') commit()
          if (e.key === 'Escape') setText(value)
        }}
        className={cn(
          'focus-ring bg-background-dark/40 h-7 w-full min-w-0 rounded border px-2 font-mono text-xs disabled:opacity-50',
          error ? 'border-destructive/50' : 'border-foreground/10',
        )}
      />
      {error && <span className="text-destructive text-xs">{error}</span>}
    </div>
  )
}
