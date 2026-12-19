// OSWorkspaceWizardTypeID selects the viewer of the wizard that starts an OS
// Config. The wizard object stores the shared WizardState block.
export const OSWorkspaceWizardTypeID = 'wizard/os/workspace'

// osWorkspaceTargetKey is the OS Config key a wizard edits: the wizard key's
// last segment under os/workspace/. Wizard keys are unique in the Space, so
// a reload or another tab opens the same draft for the same wizard.
export function osWorkspaceTargetKey(wizardKey: string): string {
  const tail = wizardKey.slice(wizardKey.lastIndexOf('/') + 1)
  return `os/workspace/${tail || 'config'}`
}
