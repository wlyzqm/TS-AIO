<script setup lang="ts">
import { nextTick, onMounted, onUnmounted, ref } from 'vue'
import { api } from './api'
const emit = defineEmits<{ unauthorized: [message: string] }>()
type Account = { provider: string; connected: boolean; updated_at: number }
type QR = { id: string; image: string; status: string; message?: string; expires_at: number; provider: string }
const names: Record<string, string> = { bilibili: 'B站', qq: 'QQ 音乐', kugou: '酷狗音乐' }
const qrPanel = ref<HTMLElement>()
const accounts = ref<Account[]>([]), qr = ref<QR>(), error = ref(''), busy = ref(false)
const status: Record<string, string> = { waiting: '等待扫码', scanned: '已扫码，请在手机上确认', confirmed: '登录成功，已保存', expired: '二维码已过期，请重新生成', failed: '登录未完成，请重新生成' }
let timer: ReturnType<typeof setTimeout> | undefined, alive = true
const controller = new AbortController()
function report(e: any) { if (e.name === 'AbortError') return; error.value = e.message; if (e.status === 401) emit('unauthorized', e.message) }
async function load() { try { accounts.value = await api('/music/accounts', 'GET', undefined, controller.signal) } catch (e) { report(e) } }
async function start(provider: string) {
  clearTimeout(timer); busy.value = true; error.value = ''; qr.value = undefined
  try { const data = await api<QR>(`/music/accounts/${provider}/qr`, 'POST', {}, controller.signal); if (!alive) return; qr.value = { ...data, provider }; timer = setTimeout(poll, 3200); await nextTick(); qrPanel.value?.scrollIntoView({ block: 'nearest' }) }
  catch (e) { report(e) } finally { busy.value = false }
}
async function poll() {
  const current = qr.value
  if (!alive || !current) return
  if (Date.now() >= current.expires_at * 1000) { current.status = 'expired'; return }
  try {
    const data = await api<{ status: string; message?: string }>(`/music/accounts/${current.provider}/qr/${current.id}`, 'POST', {}, controller.signal)
    if (qr.value !== current || !alive) return
    current.status = data.status; current.message = data.message; error.value = ''
    if (data.status === 'confirmed') { await load(); return }
    if (['expired', 'failed'].includes(data.status)) return
  } catch (e: any) { if (qr.value !== current || !alive) return; report(e); if ([401, 403, 404].includes(e.status)) { current.status = 'failed'; return } }
  if (alive && qr.value === current) timer = setTimeout(poll, 3200)
}
async function remove(provider: string) {
  if (!confirm(`移除${names[provider]}的共享登录凭据？后续点播将按匿名访问。`)) return
  busy.value = true; error.value = ''
  if (qr.value?.provider === provider) { clearTimeout(timer); qr.value = undefined }
  try { await api(`/music/accounts/${provider}`, 'DELETE', undefined, controller.signal); await load() } catch (e) { report(e) } finally { busy.value = false }
}
defineExpose({ reload: load })
onMounted(load)
onUnmounted(() => { alive = false; clearTimeout(timer); controller.abort() })
</script>

<template>
  <section class="source-accounts">
    <p class="muted">扫码绑定管理员的平台账号，供此工作区点播共用。凭据加密保存在服务端；登录不增加会员或版权权益。</p>
    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <template v-for="account in accounts" :key="account.provider">
    <article class="source-account">
      <div><strong>{{ names[account.provider] }}</strong><p class="muted">{{ account.connected ? '已保存登录凭据' : '未绑定 · 使用匿名访问' }}</p><small v-if="account.connected" class="muted">{{ new Date(account.updated_at * 1000).toLocaleString() }} · 平台提示失效时请重新扫码</small></div>
      <div class="account-actions"><button class="secondary" :disabled="busy" @click="start(account.provider)">{{ account.connected ? '重新扫码' : '扫码登录' }}</button><button v-if="account.connected" :disabled="busy" @click="remove(account.provider)">移除登录</button></div>
    </article>
    </template>
    <section v-if="qr" ref="qrPanel" class="source-qr" aria-live="polite">
      <img v-if="['waiting', 'scanned'].includes(qr.status)" :src="qr.image" :alt="names[qr.provider] + '登录二维码'" width="224" height="224">
      <strong>{{ names[qr.provider] }} · {{ qr.message || status[qr.status] }}</strong>
      <p v-if="['waiting', 'scanned'].includes(qr.status)">使用{{ qr.provider === 'qq' ? '手机 QQ' : names[qr.provider] + ' App' }}扫码并确认，二维码约三分钟有效。</p>
      <button v-if="['expired', 'failed'].includes(qr.status)" class="secondary" :disabled="busy" @click="start(qr.provider)">重新生成二维码</button>
    </section>
    <p class="form-hint">B站触发 352 时会暂停请求一分钟，可扫码后重试。Spotify 仍用于元数据与跨平台匹配；YouTube、SoundCloud、Bandcamp 和酷我暂保留公开内容访问。</p>
  </section>
</template>

<style scoped>
.source-accounts{max-width:840px}.source-account{display:flex;justify-content:space-between;align-items:center;gap:16px;border-bottom:1px solid var(--line);padding:20px 0}.source-account p{margin:6px 0}.account-actions{display:flex;gap:6px;flex-shrink:0}.source-qr{display:flex;align-items:center;flex-direction:column;gap:12px;border:1px solid var(--line);border-radius:12px;padding:20px;margin:20px 0;text-align:center}.source-qr img{background:#fff;border:8px solid #fff;border-radius:8px}.source-qr p{margin:0}.form-hint{margin-top:24px}@media(max-width:600px){.source-account{align-items:start;flex-direction:column}.source-qr img{max-width:100%;height:auto}}
</style>
