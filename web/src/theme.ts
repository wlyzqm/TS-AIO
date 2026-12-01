import { computed, ref, watch } from 'vue'

import { api, type Appearance, type AppearanceResponse } from './api'

const legacyKey = 'ts-aio-appearance'
const defaults: Appearance = { mode: 'system', color: '#dfae76', background: 'neutral' }
export const backgroundThemes = { neutral: '中性灰', slate: '雾蓝', sand: '暖沙', forest: '苔绿' }
export const themeMode = ref<Appearance['mode']>(defaults.mode)
export const themeColor = ref(defaults.color)
export const themeBackground = ref<Appearance['background']>(defaults.background)
export const themeError = ref('')
export const themeReady = ref(false)
export const themeStatus = ref('')
let account = '', generation = 0, applying = false, dirty = false
let saveTimer: ReturnType<typeof setTimeout> | undefined
let request: AbortController | undefined
let legacy: Appearance | null = null
try {
  const value = JSON.parse(localStorage.getItem(legacyKey) || 'null')
  if (value && ['system', 'light', 'dark'].includes(value.mode) && /^#[\da-f]{6}$/i.test(value.color) && value.background in backgroundThemes) legacy = value
} catch {}

function currentAppearance(): Appearance {
  return { mode: themeMode.value, color: themeColor.value, background: themeBackground.value }
}
function applyAppearance(value: Appearance) {
  applying = true
  themeMode.value = value.mode
  themeColor.value = value.color
  themeBackground.value = value.background
  applying = false
}
function consumeLegacy() {
  legacy = null
  try { localStorage.removeItem(legacyKey) } catch {}
}
export function resetAppearance() {
  generation++
  account = ''
  request?.abort()
  clearTimeout(saveTimer)
  saveTimer = undefined
  dirty = false
  themeReady.value = false
  themeError.value = ''
  themeStatus.value = ''
  applyAppearance(defaults)
}
export async function loadAppearance(userID: string) {
  resetAppearance()
  account = userID
  const version = generation
  themeStatus.value = '正在读取账号外观…'
  request = new AbortController()
  try {
    const result = await api<AppearanceResponse>('/me/appearance', 'GET', undefined, request.signal)
    if (version !== generation) return
    applyAppearance(result.appearance || legacy || defaults)
    themeReady.value = true
    themeError.value = ''
    themeStatus.value = '已从账号读取'
    if (result.appearance) consumeLegacy()
    else if (legacy) {
      dirty = true
      await saveAppearance()
      if (!dirty && version === generation) consumeLegacy()
    }
  } catch (error: any) {
    if (version !== generation || error.name === 'AbortError') return
    themeStatus.value = ''
    themeError.value = '读取账号外观失败：' + (error.message || '请检查网络后重试')
  }
}
export async function saveAppearance() {
  clearTimeout(saveTimer)
  saveTimer = undefined
  if (!account || !themeReady.value || !dirty) return
  const version = generation, value = currentAppearance()
  request?.abort()
  request = new AbortController()
  themeStatus.value = '正在保存到账号…'
  themeError.value = ''
  try {
    await api<AppearanceResponse>('/me/appearance', 'PUT', value, request.signal)
    if (version !== generation) return
    if (JSON.stringify(value) === JSON.stringify(currentAppearance())) {
      dirty = false
      consumeLegacy()
      themeStatus.value = '已保存到账号'
    }
  } catch (error: any) {
    if (version !== generation || error.name === 'AbortError') return
    themeStatus.value = ''
    themeError.value = '外观尚未保存到账号：' + (error.message || '请检查网络后重试')
  }
}
export async function retryAppearance() {
  if (themeReady.value) await saveAppearance()
  else if (account) await loadAppearance(account)
}
watch([themeMode, themeColor, themeBackground], () => {
  if (applying || !themeReady.value || !/^#[\da-f]{6}$/i.test(themeColor.value)) return
  dirty = true
  themeError.value = ''
  themeStatus.value = '等待保存…'
  clearTimeout(saveTimer)
  saveTimer = setTimeout(() => { void saveAppearance() }, 650)
}, { flush: 'sync' })
const system = window.matchMedia('(prefers-color-scheme: dark)')
const systemDark = ref(system.matches)
system.addEventListener('change', event => { systemDark.value = event.matches })
export const darkTheme = computed(() => themeMode.value === 'dark' || (themeMode.value === 'system' && systemDark.value))
function luminance(rgb: number[]) {
  return rgb.map(value => { const s = value / 255; return s <= .04045 ? s / 12.92 : ((s + .055) / 1.055) ** 2.4 }).reduce((sum, value, i) => sum + value * [.2126, .7152, .0722][i]!, 0)
}
export function accentColors(color: string, dark: boolean) {
  const rgb = [1, 3, 5].map(offset => parseInt(color.slice(offset, offset + 2), 16))
  const l = luminance(rgb)
  const ink = (l + .05) / .05 >= 1.05 / (l + .05) ? '#000000' : '#ffffff'
  // Keep the selected button color; adjust text/focus independently for readable contrast.
  const background = dark ? [48, 48, 48] : [230, 230, 230]
  const surface = luminance(background)
  let text = rgb
  for (let amount = 0; amount <= 1; amount += .05) {
    text = rgb.map(value => Math.round(value + ((dark ? 255 : 0) - value) * amount))
    const value = luminance(text)
    if ((Math.max(value, surface) + .05) / (Math.min(value, surface) + .05) >= 4.5) break
  }
  return { ink, text: `rgb(${text.join(' ')})` }
}
watch([themeMode, themeColor, darkTheme, themeBackground], () => {
  if (!/^#[\da-f]{6}$/i.test(themeColor.value)) return
  const root = document.documentElement
  root.dataset.background = themeBackground.value
  root.dataset.theme = darkTheme.value ? 'dark' : 'light'
  const accent = accentColors(themeColor.value, darkTheme.value)
  root.style.setProperty('--accent', themeColor.value)
  root.style.setProperty('--accent-ink', accent.ink)
  root.style.setProperty('--accent-text', accent.text)
}, { immediate: true })
