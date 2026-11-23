export type E911AddressPresentation = Readonly<{
  title: string
  detail: string
  action: string
  compactAction: string
  ariaLabel: string
}>

const setupCopy: E911AddressPresentation = Object.freeze({
  title: '启用 Wi-Fi Calling 前需完成紧急地址设置',
  detail: '当前 SIM 需要补充 911 地址（E911）',
  action: '补充 911 地址',
  compactAction: '现在设置',
  ariaLabel: '补充 911 紧急地址'
})

const updateCopy: E911AddressPresentation = Object.freeze({
  title: '911 紧急地址已设置',
  detail: '当前 SIM 已保存紧急地址，需要变更时可随时更新',
  action: '更新 911 地址',
  compactAction: '更新地址',
  ariaLabel: '更新 911 紧急地址'
})

export function e911AddressPresentation(configured: boolean | null | undefined): E911AddressPresentation {
  return configured === true ? updateCopy : setupCopy
}
