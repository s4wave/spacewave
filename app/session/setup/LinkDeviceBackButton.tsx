import { LuArrowLeft } from 'react-icons/lu'

import { SetupStepButton } from './SetupStep.js'

export interface LinkDeviceBackButtonProps {
  onClick: () => void
}

// LinkDeviceBackButton renders the icon-only back control that returns a link
// step to the choose step.
export function LinkDeviceBackButton({ onClick }: LinkDeviceBackButtonProps) {
  return (
    <SetupStepButton
      iconOnly
      icon={<LuArrowLeft aria-hidden />}
      label="Back"
      className="flex-none"
      onClick={onClick}
    />
  )
}
