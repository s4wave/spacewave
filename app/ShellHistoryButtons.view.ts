// The desktop shell's back and forward pair, as drawn.

type History = { depth: number; index: number; readable: boolean }

export const title = 'Desktop shell: back and forward'

export const state = (v: History) => {
  if (!v.readable) return 'Both arrows enabled (history ends unknown)'
  const back = v.index > 1
  const forward = v.index < v.depth
  if (back && forward) return 'Back and Forward enabled'
  if (back) return 'Back enabled'
  if (forward) return 'Forward enabled'
  return 'Both arrows disabled'
}

export const step = (action: string, from: History, to: History) => {
  if (action === 'Navigate') return 'the person opens something'
  if (from.index === to.index) return null
  if (action === 'Back') return 'the person presses Back'
  if (action === 'Forward') return 'the person presses Forward'
  return null
}
