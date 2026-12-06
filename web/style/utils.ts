import { createCn } from 'cnfast'

import { textSizes } from './text-sizes.generated.js'

export { textSizes }

/** cn joins class names and lets a later Tailwind class replace a conflicting one. */
export const cn = createCn({ extend: { theme: { text: textSizes } } })
