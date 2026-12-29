/** PathBar shows a file's path as the crumbs above the text. */
export function PathBar({ path, onOpen }: { path: string; onOpen?: (path: string) => void }) {
  const parts = path.split('/').filter(Boolean)
  return (
    // oxlint-disable-next-line shadcn/no-unknown-classes
    <nav className="cv-path" aria-label="Path">
      {parts.map((part, i) => {
        const last = i === parts.length - 1
        const crumbPath = parts.slice(0, i + 1).join('/')
        return (
          <span key={crumbPath}>
            <i aria-hidden>{'> '}</i>
            {last ? ' ' : null}
            <button type="button" aria-current={last || undefined} onClick={() => onOpen?.(crumbPath)}>
              {part}
            </button>{' '}
          </span>
        )
      })}
    </nav>
  )
}
