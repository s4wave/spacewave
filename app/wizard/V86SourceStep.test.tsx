import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { V86Image } from '@s4wave/sdk/vm/v86.pb.js'
import { V86WizardConfig } from '@s4wave/sdk/vm/v86-wizard.pb.js'

import type { CdnV86Catalog } from '../vm/useCdnV86Catalog.js'
import { V86SourceStep } from './V86SourceStep.js'

afterEach(cleanup)

// retryOn returns the Retry button of the card titled title: the nearest
// ancestor of the title that holds a Retry button.
function retryOn(title: string): HTMLElement {
  let el: HTMLElement | null = screen.getByText(title)
  while (el && !within(el).queryByRole('button', { name: 'Retry' })) {
    el = el.parentElement
  }
  if (!el) throw new Error('no Retry near ' + title)
  return within(el).getByRole('button', { name: 'Retry' })
}

// readyCatalog is a catalog that has listed one published image.
const readyCatalog: CdnV86Catalog = {
  status: 'ready',
  entries: [
    {
      objectKey: 'v86image-default',
      image: V86Image.create({ name: 'Aperture Linux', version: 'r1' }),
    },
  ],
}

// partialImages is the first page of a listing still being read.
const partialImages = [
  { objectKey: 'vm/image/1', image: V86Image.create({ name: 'Alpine' }) },
]

describe('V86SourceStep', () => {
  it('shows a failed listing with Retry instead of loading', async () => {
    const user = userEvent.setup()
    const retry = vi.fn()
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={[]}
        pending
        failures={[
          {
            title: 'Could not read the VM images in this Space',
            message: 'world closed',
            retry,
          },
        ]}
        onSelectInSpace={() => {}}
        catalog={readyCatalog}
        onSelectCatalog={() => {}}
      />,
    )

    expect(
      screen.getByText('Could not read the VM images in this Space'),
    ).toBeTruthy()
    expect(screen.getByText('world closed')).toBeTruthy()
    expect(screen.queryByText('Looking for VM images in this Space')).toBeNull()
    expect(screen.queryByText('No VM images in this Space')).toBeNull()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('shows loading beside the images read so far', () => {
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={partialImages}
        pending
        waiting="images"
        onSelectInSpace={() => {}}
        catalog={readyCatalog}
        onSelectCatalog={() => {}}
      />,
    )

    expect(screen.getByText('Alpine')).toBeTruthy()
    expect(screen.getByText('Looking for VM images in this Space')).toBeTruthy()
  })

  it('names the VM listing when only it is still read', () => {
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={partialImages}
        pending
        waiting="vms"
        onSelectInSpace={() => {}}
        catalog={readyCatalog}
        onSelectCatalog={() => {}}
      />,
    )

    expect(screen.getByText('Looking for VMs in this Space')).toBeTruthy()
    expect(screen.queryByText('Looking for VM images in this Space')).toBeNull()
  })

  it('keeps a stopped complete list under a notice with Retry', async () => {
    const user = userEvent.setup()
    const retry = vi.fn()
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={partialImages}
        pending={false}
        stopped={{
          title: 'This list may be out of date',
          message: 'stream reset',
          retry,
        }}
        onSelectInSpace={() => {}}
        catalog={readyCatalog}
        onSelectCatalog={() => {}}
      />,
    )

    expect(
      screen.getByText('This list may be out of date: stream reset'),
    ).toBeTruthy()
    expect(screen.getByText('Alpine')).toBeTruthy()
    expect(screen.getByText('Aperture Linux (r1)')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledOnce()
  })

  it('keeps the images read so far under each failure', async () => {
    const user = userEvent.setup()
    const retryImages = vi.fn()
    const retryVms = vi.fn()
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={partialImages}
        pending
        failures={[
          {
            title: 'Could not read the VM images in this Space',
            message: 'stream reset',
            retry: retryImages,
          },
          {
            title: 'Could not read the VMs in this Space',
            message: 'world closed',
            retry: retryVms,
          },
        ]}
        onSelectInSpace={() => {}}
        catalog={readyCatalog}
        onSelectCatalog={() => {}}
      />,
    )

    expect(
      screen.getByText('Could not read the VM images in this Space'),
    ).toBeTruthy()
    expect(
      screen.getByText('Could not read the VMs in this Space'),
    ).toBeTruthy()
    expect(screen.getAllByRole('button', { name: 'Retry' })).toHaveLength(2)
    expect(screen.getByText('Alpine')).toBeTruthy()
    expect(screen.queryByText('Looking for VM images in this Space')).toBeNull()

    await user.click(retryOn('Could not read the VMs in this Space'))
    expect(retryVms).toHaveBeenCalledOnce()
    expect(retryImages).not.toHaveBeenCalled()
    await user.click(retryOn('Could not read the VM images in this Space'))
    expect(retryImages).toHaveBeenCalledOnce()
  })

  it('lists the catalog inline and picks an image from it', async () => {
    const user = userEvent.setup()
    const onSelectCatalog = vi.fn()
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={[]}
        pending={false}
        catalog={readyCatalog}
        onSelectInSpace={() => {}}
        onSelectCatalog={onSelectCatalog}
      />,
    )

    await user.click(screen.getByRole('button', { name: /Aperture Linux/ }))
    expect(onSelectCatalog).toHaveBeenCalledWith('v86image-default')
  })

  it('shows a failed catalog with Retry', async () => {
    const user = userEvent.setup()
    const retry = vi.fn()
    render(
      <V86SourceStep
        cfg={V86WizardConfig.create()}
        existingDefault={undefined}
        inSpaceImages={[]}
        pending={false}
        catalog={{ status: 'failed', error: new Error('offline'), retry }}
        onSelectInSpace={() => {}}
        onSelectCatalog={() => {}}
      />,
    )

    expect(screen.getByText('Image catalog unavailable')).toBeTruthy()
    await user.click(screen.getByRole('button', { name: 'Retry' }))
    expect(retry).toHaveBeenCalledOnce()
  })
})
