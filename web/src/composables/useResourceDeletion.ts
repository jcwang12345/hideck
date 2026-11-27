import { ref } from 'vue'
import { ElMessage, ElMessageBox } from 'element-plus'
import { toAppError } from '../services/http'

export function useResourceDeletion() {
  const deletingID = ref('')

  async function confirmDeletion(options: {
    id: string
    title: string
    message: string
    remove: (id: string) => Promise<void>
    refresh: () => Promise<unknown>
  }) {
    if (!options.id || deletingID.value) return
    deletingID.value = options.id
    try {
      await ElMessageBox.confirm(options.message, options.title, {
        confirmButtonText: '确认删除',
        cancelButtonText: '取消',
        type: 'warning',
        closeOnClickModal: false
      })
      await options.remove(options.id)
      await options.refresh()
      ElMessage.success('已删除')
    } catch (error) {
      if (error !== 'cancel' && error !== 'close') ElMessage.error(toAppError(error).message)
    } finally {
      deletingID.value = ''
    }
  }

  return { deletingID, confirmDeletion }
}
