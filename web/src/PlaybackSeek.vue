<script setup lang="ts">
import { ref, watch } from 'vue'
const props = defineProps<{ position: number; duration: number; trackId: string; disabled: boolean }>()
const emit = defineEmits<{ seek: [position: number, trackId: string] }>()
const draft = ref<number | null>(null)
watch(() => props.trackId, () => { draft.value = null })
watch(() => props.disabled, value => { if (value) draft.value = null })
const clock = (ms: number) => `${Math.floor(ms / 60000)}:${String(Math.floor(ms / 1000) % 60).padStart(2, '0')}`
function commit(event: Event) {
  if (!props.disabled) emit('seek', Number((event.target as HTMLInputElement).value), props.trackId)
  draft.value = null
}
</script>

<template>
  <input class="playback-seek" type="range" min="0" :max="Math.max(0, duration - 1)" step="1000" :value="draft ?? position" :disabled="disabled || duration <= 0" aria-label="跳转播放进度" :aria-valuetext="`${clock(draft ?? position)} / ${clock(duration)}`" :title="clock(draft ?? position)" @input="draft = Number(($event.target as HTMLInputElement).value)" @change="commit" @pointercancel="draft = null" @keydown.esc="draft = null">
</template>

<style scoped>
.playback-seek{width:100%;min-width:0;min-height:28px;height:28px;padding:0;margin:0;border:0;accent-color:var(--accent-text);cursor:pointer;background:transparent}.playback-seek:disabled{cursor:default;opacity:.65}
</style>
