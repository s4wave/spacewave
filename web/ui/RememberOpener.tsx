import { useEffect, useState, type RefObject } from 'react'

import { openerPath, setOpener } from './return-focus.js'

/**
 * RememberOpener records which element had focus before a dialog took it.
 * Render it inside the dialog's content, so that it mounts with the content
 * and reads the focus before a child moves it or a closing menu leaves.
 */
export function RememberOpener({
  content,
}: {
  content: RefObject<Element | null>
}) {
  const [path] = useState(() =>
    document.activeElement ? openerPath(document.activeElement) : [],
  )
  useEffect(() => {
    if (content.current) setOpener(content.current, path)
  }, [content, path])
  return null
}
