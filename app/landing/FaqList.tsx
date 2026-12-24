import { useId, useState, type ReactNode } from 'react'
import { LuPlus } from 'react-icons/lu'

import { cn } from '@s4wave/web/style/utils.js'
import { Fold } from '@s4wave/web/ui/Fold.js'

// FaqEntry is one question and its answer.
export interface FaqEntry {
  question: string
  answer: ReactNode
}

// FaqList lists questions in one ruled panel and opens one answer at a time,
// starting with the first.
export function FaqList({ items }: { items: readonly FaqEntry[] }) {
  const [openIndex, setOpenIndex] = useState(0)

  return (
    <div className="border-foreground/8 bg-background-card/50 divide-foreground/6 divide-y overflow-hidden rounded-lg border">
      {items.map((item, index) => (
        <FaqRow
          key={item.question}
          item={item}
          isOpen={index === openIndex}
          onToggle={() => setOpenIndex((prev) => (prev === index ? -1 : index))}
        />
      ))}
    </div>
  )
}

// FaqRow is one question press with the answer it opens below it.
function FaqRow({
  item,
  isOpen,
  onToggle,
}: {
  item: FaqEntry
  isOpen: boolean
  onToggle: () => void
}) {
  const answerId = useId()

  return (
    <div>
      <h3>
        <button
          type="button"
          aria-expanded={isOpen}
          aria-controls={answerId}
          onClick={onToggle}
          className="text-foreground hover:bg-foreground/3 focus-visible:ring-brand/50 flex w-full items-center justify-between gap-4 px-5 py-4 text-left text-base leading-snug font-medium transition-colors focus-visible:ring-1 focus-visible:outline-none focus-visible:ring-inset @lg:px-6"
        >
          {item.question}
          <LuPlus
            aria-hidden
            className={cn(
              'size-4 shrink-0 transition duration-300',
              isOpen ? 'text-brand rotate-45' : 'text-foreground-alt/70',
            )}
          />
        </button>
      </h3>
      <div id={answerId}>
        <Fold open={isOpen}>
          <p className="text-foreground-alt max-w-prose px-5 pb-5 text-sm leading-relaxed @lg:px-6">
            {item.answer}
          </p>
        </Fold>
      </div>
    </div>
  )
}
