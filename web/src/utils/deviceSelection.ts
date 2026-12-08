export function routeDeviceStillManaged(routeDeviceId: string, currentId: string, knownIds: string[]): boolean {
  const id = String(routeDeviceId || '').trim()
  if (!id || currentId === id) return false
  if (knownIds.length > 0 && !knownIds.includes(id)) return false
  return true
}

export function firstRemainingDeviceId(knownIds: string[], currentId: string): string {
  const current = String(currentId || '').trim()
  if (current && knownIds.includes(current)) return current
  return knownIds[0] || ''
}

export function suggestedAddDeviceId(device: {
  net_interface?: string
  reader_name?: string
} | null | undefined, existingIds: readonly string[] = []): string {
  const iface = String(device?.net_interface || '').trim()
  const reader = String(device?.reader_name || '').trim()
  const base = iface || reader.replace(/[^\w.-]+/g, '_').replace(/^_+|_+$/g, '').slice(0, 48)
  const used = new Set(existingIds)
  if (!used.has(base)) return base

  if (/^wwan\d+$/.test(iface)) {
    let index = 0
    while (used.has(`wwan${index}`)) index++
    return `wwan${index}`
  }

  for (let index = 2; ; index++) {
    const suffix = `-${index}`
    const candidate = `${base.slice(0, 48 - suffix.length)}${suffix}`
    if (!used.has(candidate)) return candidate
  }
}

export function isPCSCServiceUnavailable(message: string): boolean {
  const text = String(message || '').toLowerCase()
  return text.includes('service is unavailable') ||
    text.includes('0x8010001d') ||
    text.includes('scard_e_no_service')
}
