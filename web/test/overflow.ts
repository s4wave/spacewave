import { expect } from 'vitest'

// expectNoOverflow checks that nothing inside root passes its right edge and
// that no element scrolls sideways. A truncation that clips its text on
// purpose is not a scroll.
export function expectNoOverflow(root: HTMLElement) {
  const edge = root.getBoundingClientRect().right
  const over = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => el.getBoundingClientRect().right > edge + 1)
    .map((el) => `<${el.tagName}> ${(el.textContent ?? '').slice(0, 40)}`)
  expect(over).toEqual([])
  const sideways = [...root.querySelectorAll<HTMLElement>('*')]
    .filter((el) => {
      const style = getComputedStyle(el)
      const clipped =
        style.textOverflow === 'ellipsis' ||
        style.overflowX === 'hidden' ||
        style.overflowX === 'clip'
      return !clipped && el.scrollWidth - el.clientWidth > 1
    })
    .map(
      (el) =>
        `<${el.tagName} class="${el.className}"> ${el.scrollWidth}/${el.clientWidth}`,
    )
  expect(sideways).toEqual([])
}
