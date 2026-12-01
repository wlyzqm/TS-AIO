<script setup lang="ts">
import { onMounted, onUnmounted, ref } from 'vue'
import { api } from './api'

defineProps<{ canManage: boolean }>()
const emit = defineEmits<{ unauthorized: [message: string] }>()
type Policy = { search_order: string[]; spotify_order: string[] }
type PolicyKey = keyof Policy
const sources = [
  { id: 'kuwo', name: '酷我音乐' }, { id: 'qq', name: 'QQ 音乐' },
  { id: 'kugou', name: '酷狗音乐' }, { id: 'youtube', name: 'YouTube' },
  { id: 'youtube_music', name: 'YouTube Music' }, { id: 'soundcloud', name: 'SoundCloud' },
]
const groups: { id: PolicyKey; title: string; note: string }[] = [
  { id: 'search_order', title: '自动搜歌与播放回退', note: '直接输入歌名或发送「!点歌 歌名」时依次搜索；普通歌曲无法播放时，也按此顺序匹配其他音源。手动选择平台仍优先使用所选平台。' },
  { id: 'spotify_order', title: 'Spotify 匹配顺序', note: 'Spotify 提供歌曲信息，按此顺序寻找可播放的对应版本。实际播放来源会显示在队列中。' },
]
const policy = ref<Policy>({ search_order: [], spotify_order: [] })
const loading = ref(true), loaded = ref(false), saving = ref(false), error = ref(''), notice = ref('')
const controller = new AbortController()
function report(e: any) { if (e.name === 'AbortError') return; error.value = e.message; if (e.status === 401) emit('unauthorized', e.message) }
async function reload() {
  loading.value = true; loaded.value = false; error.value = ''; notice.value = ''
  try { policy.value = await api<Policy>('/music/source-policy', 'GET', undefined, controller.signal); loaded.value = true }
  catch (e) { report(e) } finally { loading.value = false }
}
function ordered(key: PolicyKey) { return [...policy.value[key], ...sources.map(s => s.id).filter(id => !policy.value[key].includes(id))] }
function sourceName(id: string) { return sources.find(s => s.id === id)?.name || id }
function toggle(key: PolicyKey, id: string, enabled: boolean) {
  notice.value = ''
  policy.value[key] = enabled ? [...policy.value[key], id] : policy.value[key].filter(value => value !== id)
}
function move(key: PolicyKey, id: string, offset: number) {
  const values = [...policy.value[key]], from = values.indexOf(id), to = from + offset
  if (from < 0 || to < 0 || to >= values.length) return
  values.splice(from, 1); values.splice(to, 0, id); policy.value[key] = values; notice.value = ''
}
function reset() { policy.value = { search_order: ['kuwo', 'qq', 'kugou', 'youtube'], spotify_order: ['kuwo', 'qq', 'kugou', 'youtube'] }; notice.value = '' }
async function save() {
  saving.value = true; error.value = ''; notice.value = ''
  try { policy.value = await api<Policy>('/music/source-policy', 'PUT', policy.value, controller.signal); notice.value = '音源顺序已保存。后续搜索与新的音频准备按新顺序进行，已缓存或正在播放的内容继续使用当前音频。' }
  catch (e) { report(e) } finally { saving.value = false }
}
defineExpose({ reload })
onMounted(reload)
onUnmounted(() => controller.abort())
</script>

<template>
  <form class="source-policy-settings" @submit.prevent="save" :aria-busy="loading || saving">
    <p class="muted">从上往下尝试启用的音源。关闭某个音源后，仍可在发现音乐中手动选择它。</p>
    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <p v-if="notice" class="notice" role="status">{{ notice }}</p>
    <p v-if="loading" class="muted" role="status">正在读取音源顺序…</p>
    <div v-else class="source-policy-columns">
      <fieldset v-for="group in groups" :key="group.id" :disabled="!canManage || saving || !loaded" class="source-policy-group">
        <legend>{{ group.title }}</legend><p class="form-hint">{{ group.note }}</p>
        <ol class="source-policy-list" :aria-label="group.title">
          <li v-for="id in ordered(group.id)" :key="id" :class="{ 'source-disabled': !policy[group.id].includes(id) }">
            <label class="check-label"><input type="checkbox" :checked="policy[group.id].includes(id)" :aria-label="group.title + '：启用 ' + sourceName(id)" @change="toggle(group.id, id, ($event.target as HTMLInputElement).checked)"><span class="source-order-number">{{ policy[group.id].includes(id) ? policy[group.id].indexOf(id) + 1 : '—' }}</span>{{ sourceName(id) }}</label>
            <div class="source-order-actions"><button type="button" :disabled="policy[group.id].indexOf(id) <= 0" :aria-label="group.title + '：上移 ' + sourceName(id)" @click="move(group.id, id, -1)">上移</button><button type="button" :disabled="!policy[group.id].includes(id) || policy[group.id].indexOf(id) === policy[group.id].length - 1" :aria-label="group.title + '：下移 ' + sourceName(id)" @click="move(group.id, id, 1)">下移</button></div>
          </li>
        </ol>
        <p v-if="!policy[group.id].length" class="form-hint" role="alert">{{ group.id==='search_order'?'请至少启用一个自动搜歌音源。':'Spotify 播放依赖其他平台的音频，请至少保留一个匹配音源。' }}</p>
      </fieldset>
    </div>
    <p v-if="!canManage" class="form-hint">当前账号可查看音源顺序；修改需要工作区连接管理权限。</p>
    <footer v-if="canManage && loaded" class="settings-save-bar"><button type="button" class="secondary" :disabled="saving" @click="reset">恢复默认顺序</button><button class="primary" :disabled="saving || !policy.search_order.length || !policy.spotify_order.length">{{ saving ? '正在保存…' : '保存音源顺序' }}</button></footer>
  </form>
</template>
