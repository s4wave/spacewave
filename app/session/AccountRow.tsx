import { LuLock, LuPencil, LuUser } from 'react-icons/lu'

import { Button } from '@s4wave/web/ui/button.js'
import {
  LauncherRow,
  LauncherRowButton,
  LauncherRowText,
} from '@s4wave/web/ui/launcher.js'

import type { AccountRowState } from './account-row-state.js'
import { DisplayNameForm } from './DisplayNameEditor.js'
import type { DisplayNameEditor } from './display-name-editor.js'

export type { AccountRowState } from './account-row-state.js'

// AccountRow renders one account in the session picker as a launcher row:
// the whole row picks the account, and the naming action its state allows
// trails it; while a name is edited the row holds the name field instead.
// editor drives the field and must match row.
export function AccountRow(props: {
  row: AccountRowState
  sessionIndex: number
  title: string
  subtitle: string
  editor: DisplayNameEditor
  onSelect: () => void
}) {
  const { row } = props
  const testProps = {
    'data-testid': 'session-card',
    'data-session-index': props.sessionIndex || '',
  }

  if (
    row.kind === 'editing' ||
    row.kind === 'saving' ||
    row.kind === 'failed'
  ) {
    return (
      <LauncherRow icon={LuUser} active {...testProps}>
        <DisplayNameForm
          editor={props.editor}
          label={`Name for ${props.title}`}
        />
      </LauncherRow>
    )
  }

  return (
    <LauncherRow
      icon={LuUser}
      trailing={
        <AccountRowAction
          row={row}
          title={props.title}
          onName={props.editor.start}
        />
      }
      {...testProps}
    >
      <LauncherRowButton onClick={props.onSelect}>
        <LauncherRowText title={props.title} detail={props.subtitle} />
      </LauncherRowButton>
    </LauncherRow>
  )
}

// AccountRowAction renders the naming action a viewing row offers: Name for
// an unnamed local account, a pencil to rename a named one, and a lock on a PIN
// account, which can only be named once it is open.
function AccountRowAction(props: {
  row: AccountRowState
  title: string
  onName: () => void
}) {
  const { row } = props
  if (row.kind === 'unnamed') {
    return (
      <Button
        variant="brandGhost"
        size="sm"
        onClick={props.onName}
        aria-label={`Name ${props.title}`}
      >
        Name
      </Button>
    )
  }
  if (row.kind === 'named' && row.renamable) {
    return (
      <Button
        variant="muted"
        size="iconSm"
        onClick={props.onName}
        aria-label={`Rename ${props.title}`}
      >
        <LuPencil aria-hidden className="icon-stroke-thin size-4" />
      </Button>
    )
  }
  if (row.kind === 'locked' || (row.kind === 'named' && row.pin)) {
    const label = 'Opens with a PIN'
    return (
      <span
        role="img"
        aria-label={label}
        title={label}
        className="text-foreground-alt/60 flex size-8 items-center justify-center"
      >
        <LuLock aria-hidden className="icon-stroke-thin size-4" />
      </span>
    )
  }
  return null
}
