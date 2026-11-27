import { onScopeDispose, ref } from 'vue'
import { ElMessage } from 'element-plus'
import { devicesService } from '../services/devices'
import { toAppError } from '../services/http'
import type { CarrierWebsheetInfo } from '../types/api'

export function useE911Websheet(refresh: () => Promise<void>) {
  const e911Starting = ref(false)
  const e911WebsheetOpen = ref(false)
  const e911Websheet = ref<CarrierWebsheetInfo | null>(null)
  let disposed = false

  onScopeDispose(() => { disposed = true })

  async function openE911Websheet(deviceID?: string) {
    if (!deviceID || e911Starting.value || e911WebsheetOpen.value) return
    e911Starting.value = true
    try {
      const result = await devicesService.startE911Websheet(deviceID)
      if (disposed) return
      if (!result.ok) throw new Error(result.error.message || 'E911 地址设置页面打开失败')
      e911Websheet.value = result.data
      e911WebsheetOpen.value = true
    } catch (error: unknown) {
      if (!disposed) ElMessage.error(toAppError(error).message || 'E911 地址设置页面打开失败')
    } finally {
      e911Starting.value = false
    }
  }

  async function finishE911Websheet() {
    e911WebsheetOpen.value = false
    e911Websheet.value = null
    await refresh()
  }

  return { e911Starting, e911WebsheetOpen, e911Websheet, openE911Websheet, finishE911Websheet }
}
