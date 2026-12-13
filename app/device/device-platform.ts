import type { Device } from '@s4wave/sdk/device/device.pb.js'

// osNames names each reported operating system in the owner's words.
const osNames: Record<string, string> = {
  linux: 'Linux',
  darwin: 'macOS',
  windows: 'Windows',
  freebsd: 'FreeBSD',
  android: 'Android',
  ios: 'iOS',
  js: 'Browser',
}

/**
 * formatDevicePlatform names a Device's operating system and architecture as
 * one line, such as "Linux · arm64", or returns '' when neither is reported.
 * An operating system without a known name keeps its reported id.
 */
export function formatDevicePlatform(
  platform: Device['platform'] | undefined,
): string {
  const os = platform?.os ?? ''
  return [osNames[os] ?? os, platform?.arch ?? ''].filter(Boolean).join(' · ')
}
