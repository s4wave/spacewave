import React from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { cleanup, render, screen } from '@testing-library/react'
import userEvent from '@testing-library/user-event'

import { RebootPolicy } from '@go/github.com/s4wave/spacewave/os/system/system.pb.js'
import { MachineOSView } from './MachineOSView.js'

describe('MachineOSView', () => {
  afterEach(() => {
    cleanup()
  })

  it('shows Reboot now only when readyToReboot, renders diff, and separates apps', async () => {
    const user = userEvent.setup()
    const onPolicyChange = vi.fn()
    const onRequestReboot = vi.fn()
    const onRollback = vi.fn()
    const onOpenConsole = vi.fn()

    render(
      React.createElement(MachineOSView, {
        machineName: 'Garage Pi',
        config: {
          objectKey: 'os/release/garage-pi',
          rebootPolicy: RebootPolicy.MANUAL,
        },
        revision: {
          accepted: {
            hash: { hash: new Uint8Array([0xaa, 0xbb, 0xcc, 0xdd]) },
          },
          update: {
            case: 'readyToReboot',
            value: { hash: { hash: new Uint8Array([0x11, 0x22, 0x33, 0x44]) } },
          },
        },
        diff: {
          added: ['usr/bin/caddy'],
          changed: ['etc/os-release'],
          removed: ['usr/bin/old'],
        },
        services: [
          {
            name: 'home-assistant',
            image: 'oci://ghcr.io/home-assistant/core:latest',
            status: 'running',
          },
        ],
        onPolicyChange,
        onRequestReboot,
        onRollback,
        onOpenConsole,
      }),
    )

    expect(screen.getByRole('status').textContent).toContain('Ready to reboot')
    expect(screen.getByText('+ usr/bin/caddy')).toBeTruthy()
    expect(screen.getByText('home-assistant')).toBeTruthy()

    await user.click(screen.getByRole('button', { name: /reboot now/i }))
    expect(onRequestReboot).toHaveBeenCalledOnce()

    await user.click(screen.getByRole('button', { name: /roll back/i }))
    expect(onRollback).toHaveBeenCalledOnce()

    await user.selectOptions(
      screen.getByLabelText('Update policy'),
      String(RebootPolicy.AUTO_LATEST),
    )
    expect(onPolicyChange).toHaveBeenCalledWith(RebootPolicy.AUTO_LATEST)

    await user.click(screen.getByRole('button', { name: /open console/i }))
    expect(onOpenConsole).toHaveBeenCalledOnce()
  })

  it('hides Reboot now when up to date', () => {
    render(
      React.createElement(MachineOSView, {
        machineName: 'Garage Pi',
        config: {
          objectKey: 'os/release/garage-pi',
          rebootPolicy: RebootPolicy.AUTO_LATEST,
        },
        revision: {
          accepted: { hash: { hash: new Uint8Array([0xaa, 0xbb]) } },
        },
        services: [],
        onPolicyChange: vi.fn(),
        onRequestReboot: vi.fn(),
        onOpenConsole: vi.fn(),
      }),
    )

    expect(screen.queryByRole('button', { name: /reboot now/i })).toBeNull()
    expect(screen.getByRole('status').textContent).toBe('Up to date')
  })

  it('disables an action whose caller gives a reason, and shows the reason', async () => {
    const user = userEvent.setup()
    render(
      React.createElement(MachineOSView, {
        machineName: 'Garage Pi',
        config: {
          objectKey: 'os/release/garage-pi',
          rebootPolicy: RebootPolicy.MANUAL,
        },
        revision: {
          update: {
            case: 'readyToReboot',
            value: { hash: { hash: new Uint8Array([0x11, 0x22]) } },
          },
        },
        services: [],
        policyUnavailableReason: 'Policy is set elsewhere.',
        rebootUnavailableReason: 'Approve on the Machine.',
        onOpenConsole: vi.fn(),
      }),
    )

    const select = screen.getByLabelText('Update policy') as HTMLSelectElement
    const reboot = screen.getByRole('button', {
      name: /reboot now/i,
    }) as HTMLButtonElement
    expect(select.disabled).toBe(true)
    expect(reboot.disabled).toBe(true)
    for (const [el, reason] of [
      [select, 'Policy is set elsewhere.'],
      [reboot, 'Approve on the Machine.'],
    ] as const) {
      const id = el.getAttribute('aria-describedby')
      expect(id && document.getElementById(id)?.textContent).toBe(reason)
    }
    await user.click(reboot)
    expect(select.value).toBe(String(RebootPolicy.MANUAL))
  })
})
