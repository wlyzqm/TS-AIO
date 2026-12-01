<script setup lang="ts">
import { computed, onMounted, onUnmounted, ref } from 'vue'
import { api } from './api'
const emit = defineEmits<{ unauthorized: [message: string] }>()
type SSHConfig = { enabled: boolean; mode: 'ssh_config' | 'manual'; host: string; user: string; port: number; identity_file: string }
type SSHHost = { name: string; hostname: string; user: string; port: number; identity_file: string }
type TunnelStatus = { state: string; message: string; connected_at?: string }
type DomesticSettings = { config: SSHConfig; status: TunnelStatus }
const proxy = ref(''), originalProxy = ref(''), hasPassword = ref(false), loading = ref(true), loaded = ref(false), saving = ref(false)
const error = ref(''), notice = ref(''), domesticError = ref(''), domesticNotice = ref(''), hostsError = ref('')
const config = ref<SSHConfig>({ enabled: false, mode: 'ssh_config', host: '', user: '', port: 22, identity_file: '' })
const status = ref<TunnelStatus>({ state: 'disabled', message: '国内音源直接连接' })
const hosts = ref<SSHHost[]>([]), domesticSaving = ref(false), testing = ref(false), reconnecting = ref(false)
const busy = computed(() => domesticSaving.value || testing.value || reconnecting.value)
const selectedHost = computed(() => hosts.value.find(host => host.name === config.value.host))
const statusLabels: Record<string, string> = { disabled: '直连', connecting: '连接中', ready: '已连接', error: '连接失败' }
const controller = new AbortController()
let timer: ReturnType<typeof setTimeout> | undefined, alive = true
function report(e: any, domestic = false) { if (e.name === 'AbortError') return; if (domestic) domesticError.value = e.message; else error.value = e.message; if (e.status === 401) emit('unauthorized', e.message) }
async function loadHosts() {
  hostsError.value = ''
  try { hosts.value = await api<SSHHost[]>('/music/ssh-hosts', 'GET', undefined, controller.signal) }
  catch (e: any) { if (e.name !== 'AbortError') hostsError.value = e.message; if (e.status === 401) emit('unauthorized', e.message) }
}
async function reload() {
  loading.value = true; loaded.value = false; error.value = ''; domesticError.value = ''; notice.value = ''; domesticNotice.value = ''
  try {
    const [foreign, domestic] = await Promise.all([
      api<{ proxy: string; has_password: boolean }>('/music/network', 'GET', undefined, controller.signal),
      api<DomesticSettings>('/music/domestic-network', 'GET', undefined, controller.signal),
    ])
    proxy.value = originalProxy.value = foreign.proxy; hasPassword.value = foreign.has_password
    config.value = domestic.config; status.value = domestic.status
    if (!config.value.host) config.value.mode = 'ssh_config'
    loaded.value = true
  } catch (e) { report(e) } finally { loading.value = false }
}
async function saveForeign() {
  saving.value = true; error.value = ''; notice.value = ''
  try {
    if (proxy.value !== originalProxy.value) await api('/music/network', 'PUT', { proxy: proxy.value }, controller.signal)
    const data = await api<{ proxy: string; has_password: boolean }>('/music/network', 'GET', undefined, controller.signal)
    proxy.value = originalProxy.value = data.proxy; hasPassword.value = data.has_password; notice.value = '国外音乐代理已保存。'
  } catch (e) { report(e) } finally { saving.value = false }
}
function changeMode() { config.value.host = ''; domesticError.value = ''; domesticNotice.value = '' }
async function saveDomestic() {
  domesticSaving.value = true; domesticError.value = ''; domesticNotice.value = ''
  try {
    const data = await api<DomesticSettings>('/music/domestic-network', 'PUT', config.value, controller.signal)
    config.value = data.config; status.value = data.status
    domesticNotice.value = '国内出口已保存，后续音源请求使用此设置。已准备好的音频继续播放。'
  } catch (e) { report(e, true) } finally { domesticSaving.value = false }
}
async function testDomestic() {
  testing.value = true; domesticError.value = ''; domesticNotice.value = ''
  try { const result = await api<{ message: string }>('/music/domestic-network/test', 'POST', config.value, controller.signal); domesticNotice.value = result.message + '；测试没有更改已保存的设置。' }
  catch (e) { report(e, true) } finally { testing.value = false }
}
async function reconnect() {
  reconnecting.value = true; domesticError.value = ''; domesticNotice.value = ''
  try { const data = await api<DomesticSettings>('/music/domestic-network/reconnect', 'POST', {}, controller.signal); status.value = data.status; domesticNotice.value = '已重新连接保存的 SSH 出口。' }
  catch (e) { report(e, true) } finally { reconnecting.value = false }
}
async function pollStatus() {
  if (loaded.value && !document.hidden && !busy.value) {
    try { const data = await api<DomesticSettings>('/music/domestic-network', 'GET', undefined, controller.signal); status.value = data.status }
    catch (e: any) { if (e.status === 401) emit('unauthorized', e.message) }
  }
  if (alive) timer = setTimeout(pollStatus, 3000)
}
defineExpose({ reload })
onMounted(() => { void reload(); void loadHosts(); void pollStatus() })
onUnmounted(() => { alive = false; clearTimeout(timer); controller.abort() })
</script>

<template>
  <div class="music-network-settings">
    <p v-if="loading" class="muted" role="status">正在读取网络设置…</p>
    <form class="settings-form network-section" @submit.prevent="saveDomestic" :aria-busy="loading || busy">
      <header class="network-heading"><div><h3>国内音源出口</h3><p class="muted">通过一台国内机器转发搜索、登录、取流和音频下载。对方只需 SSH，歌曲缓存和解码保留在 AIO 主机。</p></div><span :class="['status', status.state === 'error' ? 'off' : '']">{{ statusLabels[status.state] || status.state }}</span></header>
      <fieldset :disabled="loading || busy || !loaded">
        <label class="check-label"><input v-model="config.enabled" name="domestic-enabled" type="checkbox">启用 SSH 国内转发</label>
        <label>连接方式<select v-model="config.mode" name="domestic-mode" @change="changeMode"><option value="ssh_config">读取系统 SSH 配置</option><option value="manual">手动填写连接</option></select></label>
        <template v-if="config.mode === 'ssh_config'">
          <label>SSH 主机<select v-model="config.host" name="domestic-ssh-host"><option value="" disabled>请选择服务器上的 SSH 主机</option><option v-if="config.host && !selectedHost" :value="config.host">{{ config.host }}（已保存）</option><option v-for="host in hosts" :key="host.name" :value="host.name">{{ host.name }} · {{ host.user }}@{{ host.hostname }}:{{ host.port }}</option></select></label>
          <p class="form-hint">读取 AIO 服务运行用户的 ~/.ssh/config，包含 Include 引入的主机；不是当前浏览器所在电脑的配置。</p>
          <p v-if="selectedHost" class="form-hint network-host-detail">{{ selectedHost.user }}@{{ selectedHost.hostname }}:{{ selectedHost.port }}<span v-if="selectedHost.identity_file"> · 私钥 {{ selectedHost.identity_file }}</span></p>
          <p v-if="hostsError" class="error" role="alert">{{ hostsError }}</p><p v-else-if="!hosts.length" class="form-hint">未发现可选择的主机，可切换为手动填写。</p>
          <button type="button" class="secondary" @click="loadHosts">重新读取 SSH 主机</button>
        </template>
        <template v-else>
          <div class="network-connection-fields"><label>主机名或 IP<input v-model.trim="config.host" name="domestic-host" autocomplete="off" placeholder="例如：192.0.2.10" maxlength="253"></label><label>SSH 端口<input v-model.number="config.port" name="domestic-port" type="number" min="1" max="65535" required></label></div>
          <label>SSH 用户<input v-model.trim="config.user" name="domestic-user" autocomplete="off" placeholder="留空使用服务进程的系统用户名" maxlength="128"></label>
          <label>私钥文件路径<input v-model.trim="config.identity_file" name="domestic-identity" autocomplete="off" placeholder="例如：~/.ssh/id_ed25519" maxlength="4096"></label>
          <p class="form-hint">填写 AIO 服务器上已有的私钥路径；留空使用 SSH Agent 或默认密钥。不上传或显示私钥内容。</p>
        </template>
        <p class="form-hint">主机须已加入服务器的 known_hosts。仅使用密钥或 SSH Agent，无头服务无法交互输入密码。转发失败时会尝试下一音源，不会静默改为本机直连。</p>
      </fieldset>
      <p class="form-hint" role="status">{{ status.message }}</p>
      <p v-if="domesticError" class="error" role="alert">{{ domesticError }}</p><p v-if="domesticNotice" class="notice" role="status">{{ domesticNotice }}</p>
      <footer class="settings-save-bar network-actions"><button type="button" class="secondary" :disabled="loading || busy || !loaded || !config.host" @click="testDomestic">{{ testing ? '正在测试…' : '测试此连接' }}</button><button type="button" class="secondary" :disabled="loading || busy || !loaded || status.state === 'disabled'" @click="reconnect">{{ reconnecting ? '重新连接中…' : '重连已保存出口' }}</button><button class="primary" :disabled="loading || busy || !loaded">{{ domesticSaving ? '正在保存…' : '保存国内出口' }}</button></footer>
    </form>
    <form class="settings-form network-section" @submit.prevent="saveForeign" :aria-busy="loading || saving">
      <h3>国外音乐代理</h3><p class="muted">Spotify 元数据、YouTube、SoundCloud 和国外音频下载使用独立出口。</p>
      <fieldset :disabled="loading || saving || !loaded"><label>代理地址<input v-model="proxy" name="music-proxy" autocomplete="off" placeholder="http://127.0.0.1:1080 或 socks5://127.0.0.1:1080" maxlength="2048"></label><p class="form-hint">留空跟随服务进程的 HTTPS 代理环境变量，填写 direct 强制直连。</p><p v-if="hasPassword" class="form-hint">已保存的密码不回显。更改时请填写完整代理地址，包括所需账号密码。</p></fieldset>
      <p v-if="error" class="error" role="alert">{{ error }}</p><p v-if="notice" class="notice" role="status">{{ notice }}</p>
      <footer class="settings-save-bar"><button class="primary" :disabled="loading || saving || !loaded">{{ saving ? '正在保存…' : '保存国外代理' }}</button></footer>
    </form>
  </div>
</template>

<style scoped>
.music-network-settings{display:grid;gap:28px;min-width:0}.network-section{max-width:820px}.network-section fieldset{display:grid;gap:16px}.network-section label.check-label{display:flex;align-items:center;gap:10px}.network-section .check-label input[type=checkbox]{width:18px;height:18px;flex:none}.network-section+.network-section{padding-top:24px;border-top:1px solid var(--line)}.network-heading{display:flex;align-items:flex-start;gap:16px}.network-heading>div{min-width:0;flex:1}.network-heading h3,.network-section>h3{margin:0 0 8px}.network-heading .status{flex-shrink:0;margin-top:3px}.network-connection-fields{display:grid;grid-template-columns:minmax(0,1fr) 132px;gap:16px}.network-host-detail{overflow-wrap:anywhere}.network-actions{flex-wrap:wrap}.network-section fieldset>button{margin:0 0 16px}@media(max-width:540px){.network-connection-fields{grid-template-columns:minmax(0,1fr)}.network-heading{flex-wrap:wrap}.network-actions>button{flex:1 1 140px}}
</style>
