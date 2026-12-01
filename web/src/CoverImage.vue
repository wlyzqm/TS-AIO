<script setup lang="ts">
import { computed, ref, watch } from 'vue'
const props = defineProps<{ src: string }>()
const failed = ref(false)
const source = computed(() => {
  try {
    const url = new URL(props.src, 'https://www.bilibili.com')
    if (!['http:', 'https:'].includes(url.protocol)) return ''
    url.protocol = 'https:'
    return url.hostname.endsWith('.hdslb.com') ? '/api/music/cover?url=' + encodeURIComponent(url.href) : url.href
  } catch { return '' }
})
watch(source, () => { failed.value = false })
</script>

<template><img v-if="source && !failed" :src="source" alt="" decoding="async" referrerpolicy="no-referrer" @error="failed = true"></template>
