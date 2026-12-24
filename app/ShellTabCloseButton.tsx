import { LuX } from 'react-icons/lu'
import { getTabDisplayName, type ShellTab } from '@s4wave/app/shell-tab.js'

// ShellTabCloseButtonProps are the props for ShellTabCloseButton.
interface ShellTabCloseButtonProps {
  tab: ShellTab
  onClose: (tabId: string) => void
}

// ShellTabCloseButton closes the tab it sits in. It keeps its pointer and key
// events from the tab around it, which would select or drag the tab.
export function ShellTabCloseButton({
  tab,
  onClose,
}: ShellTabCloseButtonProps) {
  return (
    <button
      type="button"
      className="flexlayout__tab_button_trailing"
      title="Close tab"
      aria-label={'Close ' + getTabDisplayName(tab)}
      onPointerDown={(event) => event.stopPropagation()}
      onKeyDown={(event) => event.stopPropagation()}
      onClick={(event) => {
        event.stopPropagation()
        onClose(tab.id)
      }}
    >
      <LuX className="size-2.5" />
    </button>
  )
}
