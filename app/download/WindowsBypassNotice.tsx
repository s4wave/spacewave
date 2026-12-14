import { useId, useState } from 'react'
import { LuChevronDown, LuShieldAlert } from 'react-icons/lu'

import { ViewerNotice } from '@s4wave/web/object/ViewerNotice.js'
import { DashboardButton } from '@s4wave/web/ui/DashboardButton.js'
import { cn } from '@s4wave/web/style/utils.js'

import { windowsNoticeLead } from './download-copy.js'

// WindowsBypassNotice warns that Windows SmartScreen can stop a newly
// published release the first time it runs, as a warning ViewerNotice whose
// Show steps press opens how to confirm the publisher and run it anyway.
// The press wraps under the text on a phone, and the steps stay collapsed
// until asked for.
export function WindowsBypassNotice() {
  const [isOpen, setOpen] = useState(false)
  const stepsId = useId()

  return (
    <div className="border-foreground/8 overflow-hidden rounded-lg border [&>div:first-child]:px-4 [&>div:first-child]:py-2">
      <ViewerNotice
        testId="windows-smartscreen-notice"
        tone="warning"
        icon={<LuShieldAlert />}
        actions={
          <DashboardButton
            icon={
              <LuChevronDown
                className={cn(
                  'size-3.5 transition-transform',
                  isOpen && 'rotate-180',
                )}
              />
            }
            aria-expanded={isOpen}
            aria-controls={stepsId}
            onClick={() => setOpen((v) => !v)}
          >
            {isOpen ? 'Hide steps' : 'Show steps'}
          </DashboardButton>
        }
      >
        {windowsNoticeLead}
      </ViewerNotice>
      <div
        id={stepsId}
        className={cn(
          'grid transition-all duration-300 ease-in-out',
          isOpen
            ? 'grid-rows-expand opacity-100'
            : 'grid-rows-collapse opacity-0',
        )}
      >
        <div className="overflow-hidden" hidden={!isOpen}>
          <div className="text-foreground-alt flex flex-col gap-3 px-4 py-4 text-sm leading-relaxed">
            <ol className="ml-4 list-decimal space-y-2">
              <li>Open the Spacewave installer you downloaded.</li>
              <li>
                If Windows shows{' '}
                <strong className="text-foreground">
                  Windows protected your PC
                </strong>
                , click <strong className="text-foreground">More info</strong>.
              </li>
              <li>
                Check that the publisher is{' '}
                <strong className="text-foreground">
                  Aperture Robotics, LLC.
                </strong>{' '}
                Then click{' '}
                <strong className="text-foreground">Run anyway</strong>.
              </li>
              <li>Spacewave installs itself, so you only do this once.</li>
            </ol>
            <p className="text-xs">
              Windows shows this for a new release until enough people have run
              it, even though the release is signed.
            </p>
          </div>
        </div>
      </div>
    </div>
  )
}
