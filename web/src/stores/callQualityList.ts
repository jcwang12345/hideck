import { defineStore } from 'pinia'

export type QualityFilters = {
  dates: string[] | null
  employee: string
  number: string
  status: string
  review: string
}

export function emptyQualityFilters(): QualityFilters {
  return { dates: [], employee: '', number: '', status: '', review: '' }
}

export const useCallQualityList = defineStore('call-quality-list', {
  state: () => ({
    owner: '',
    filters: emptyQualityFilters(),
    page: 1,
    scrollTop: 0,
    ids: [] as string[]
  }),
  actions: {
    openFor(owner: string) {
      if (this.owner === owner) return
      this.$reset()
      this.owner = owner
    }
  }
})
