import type { ReactNode } from 'react'
import { LuGitBranch } from 'react-icons/lu'

import { WizardNameField } from '@s4wave/app/wizard/WizardNameField.js'
import {
  WizardShell,
  type WizardShellProps,
} from '@s4wave/app/wizard/WizardShell.js'
import { useParams } from '@s4wave/web/router/router-context.js'

const noop = () => {}

// base is the wizard every fixture starts from: a two-step Git repository
// wizard on its name step, ready to create.
const base: WizardShellProps = {
  wizardKey: 'wizard/git-repo-1',
  icon: <LuGitBranch />,
  title: 'New Git Repository',
  steps: ['Source', 'Name'],
  step: 1,
  onBack: noop,
  onCancel: noop,
  cancel: { status: 'idle' },
  finish: { status: 'idle' },
  action: { kind: 'finish', onFinish: noop, ready: true },
}

// nameField renders the name step's field with a value and an optional error.
function nameField(value: string, error?: string): ReactNode {
  return (
    <WizardNameField
      label="Repository name"
      value={value}
      onChange={noop}
      error={error}
    />
  )
}

// fixtures are the wizard states the sweep opens, by the route's state
// segment.
const fixtures: Record<
  string,
  { props?: Partial<WizardShellProps>; body: ReactNode }
> = {
  source: {
    props: {
      step: 0,
      action: { kind: 'next', onNext: noop, ready: true },
    },
    body: (
      <p className="text-foreground-alt text-xs">
        The source step's configuration editor renders here.
      </p>
    ),
  },
  name: { body: nameField('spacewave') },
  invalid: {
    props: { action: { kind: 'finish', onFinish: noop, ready: false } },
    body: nameField(
      'Spacewave Repo',
      'Use lowercase letters, numbers, or hyphens.',
    ),
  },
  creating: {
    props: { finish: { status: 'finishing' } },
    body: nameField('spacewave'),
  },
  failed: {
    props: {
      finish: { status: 'failed', error: 'the repository name is taken' },
    },
    body: nameField('spacewave'),
  },
  unsupported: {
    props: { finish: { status: 'unsupported' } },
    body: nameField('spacewave'),
  },
}

// WizardShellDebug renders WizardShell in one fixture state, with the viewport
// as its pane, for the viewer sweep. The route's state segment picks the
// fixture. An unknown or missing one shows the name step.
export function WizardShellDebug() {
  const { state: name } = useParams()
  const fixture = fixtures[name ?? ''] ?? fixtures.name
  return (
    <div className="bg-background viewer-pane h-full w-full">
      <h1 className="sr-only">Wizard</h1>
      <WizardShell {...base} {...fixture.props}>
        {fixture.body}
      </WizardShell>
    </div>
  )
}
