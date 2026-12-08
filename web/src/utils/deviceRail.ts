import type { DeviceMgmtListItem } from '../types/api'
import { isDeviceMissing } from './deviceLifecycle'

type RailIdentity = Pick<DeviceMgmtListItem, 'rail_imei' | 'modem'>

export function deviceIMEI(device?: RailIdentity | null): string {
  return [device?.rail_imei, device?.modem?.imei].find(imei => /^\d{14,15}$/.test(imei ?? '')) || ''
}

export function duplicateIMEISuffixes(devices: Iterable<RailIdentity>): Set<string> {
  const seen = new Set<string>()
  const duplicates = new Set<string>()
  for (const device of devices) {
    const suffix = deviceIMEI(device).slice(-8)
    if (!suffix) continue
    if (seen.has(suffix)) duplicates.add(suffix)
    seen.add(suffix)
  }
  return duplicates
}

export function railPhone(device: DeviceMgmtListItem): string {
  return isDeviceMissing(device) ? '' : device.rail_phone || ''
}
