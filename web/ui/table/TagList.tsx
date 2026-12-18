// Adapted from the tag cells of Beautiful UI's RecordsTable
// (https://www.beautifului.dev/#records-table).
// Copyright (c) 2026 Shane Levine. Licensed under the MIT License; the full
// license text is in ATTRIBUTION.md.
// SPDX-License-Identifier: MIT
import { useLayoutEffect, useRef, useState } from 'react'

import { cn } from '@s4wave/web/style/utils.js'

import { fitTags } from './table-utils.js'
import { toneChip, type ChipTone } from './tones.js'

// TableTag is one tag: its words and an optional tone.
export interface TableTag {
  label: string
  tone?: ChipTone
}

// TagListProps are the tags of one record, in the order they show.
export interface TagListProps {
  tags: readonly TableTag[]
  // label names what the tags are, such as Categories, for the cell's title.
  label?: string
  className?: string
}

// TagList draws a record's tags as chips on one line, as many as its cell
// holds, then "+N" for the rest. It measures the chips off screen and fits
// again whenever the cell resizes; the title lists every tag.
export function TagList({ tags, label, className }: TagListProps) {
  // box is the cell's visible row; measure is the hidden copy of every chip.
  const box = useRef<HTMLDivElement>(null)
  const measure = useRef<HTMLDivElement>(null)
  const [shown, setShown] = useState(tags.length)

  // Fit the chips to the cell now and each time the cell resizes.
  useLayoutEffect(() => {
    // Both rows mount together; nothing fits until they have.
    const el = box.current
    const m = measure.current
    if (!el || !m) return

    // update fits the chips that the cell's current width holds.
    const update = () => {
      // Read each chip's width and the "+N" chip's from the hidden copy.
      const widths = Array.from(
        m.querySelectorAll<HTMLElement>('[data-tag]'),
        (t) => t.offsetWidth,
      )
      const more = m.querySelector<HTMLElement>('[data-more]')?.offsetWidth ?? 0
      setShown(fitTags(widths, more, el.clientWidth))
    }

    // Fit now, then again on every resize until the tags change.
    update()
    const observer = new ResizeObserver(update)
    observer.observe(el)
    return () => observer.disconnect()
  }, [tags])

  // The title lists every tag; the visible row shows the first shown.
  const all = tags.map((t) => t.label).join(', ')
  const hidden = tags.length - shown
  return (
    <div
      ref={box}
      title={label ? `${label}: ${all}` : all}
      className={cn(
        'relative flex min-w-0 flex-1 items-center gap-1 overflow-hidden',
        className,
      )}
    >
      <div
        ref={measure}
        aria-hidden
        className="pointer-events-none invisible absolute flex gap-1"
      >
        {tags.map((t) => (
          <Tag key={t.label} tag={t} data-tag="" />
        ))}
        <More n={tags.length} data-more="" />
      </div>
      {tags.slice(0, shown).map((t) => (
        <Tag key={t.label} tag={t} />
      ))}
      {hidden > 0 && <More n={hidden} />}
    </div>
  )
}

// Tag is one chip.
function Tag({ tag, ...rest }: { tag: TableTag; 'data-tag'?: string }) {
  return (
    <span
      {...rest}
      className={cn(
        'inline-flex h-5 shrink-0 items-center rounded-md border px-1.5 text-xs whitespace-nowrap',
        toneChip[tag.tone ?? 'neutral'],
      )}
    >
      {tag.label}
    </span>
  )
}

// More is the chip that counts the tags that did not fit.
function More({ n, ...rest }: { n: number; 'data-more'?: string }) {
  return (
    <span
      {...rest}
      className="text-foreground-alt shrink-0 text-xs tabular-nums"
    >
      +{n}
    </span>
  )
}
