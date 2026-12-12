import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { SettingsRow } from '@s4wave/web/ui/SettingsSection.js'
import { LuEye, LuEyeOff } from 'react-icons/lu'

import { useShowTechnicalDetails } from './useShowTechnicalDetails.js'

// TechnicalDetailsRow is the one control of the technical details choice on a
// settings page. Each section reads the choice and shows its own details in
// place, so the page carries one switch instead of one per section.
export function TechnicalDetailsRow() {
  const [show, setShow] = useShowTechnicalDetails()
  return (
    <SettingsRow
      title="Technical details"
      description="Peer IDs and protocol terms."
      action={
        <DashboardButton
          icon={
            show ? (
              <LuEyeOff aria-hidden className="size-3.5" />
            ) : (
              <LuEye aria-hidden className="size-3.5" />
            )
          }
          aria-label={
            show ? 'Hide technical details' : 'Show technical details'
          }
          aria-pressed={show}
          onClick={() => setShow(!show)}
          className="w-full justify-center"
        >
          {show ? 'Hide' : 'Show'}
        </DashboardButton>
      }
    />
  )
}
