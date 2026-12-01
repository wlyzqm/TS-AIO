<script setup lang="ts">
defineProps<{name:string,size?:number}>()
const mediaIcons=new Set(['play','pause','stop','next','previous'])
const paths:Record<string,string>={
 settings:'M4 7h16 M4 17h16 M9 4v6 M15 14v6',
palette:'M12 3a9 9 0 1 0 0 18h1a2 2 0 0 0 0-4h-1a2 2 0 0 1 0-4h5a4 4 0 0 0 4-4c0-4-5-6-9-6 M7 8h.01 M12 6h.01 M17 8h.01 M6 13h.01', shuffle:'m3 5 4 0 10 14h4 M17 15l4 4-4 4 M3 19h4l10-14h4 M17 1l4 4-4 4', repeat:'M4 7h13l-3-3 M20 17H7l3 3 M20 7v5 M4 17v-5', stop:'M5 5h14v14H5z',
file:'M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8z M14 2v6h6',
 search:'m21 21-4.4-4.4 M19 10.5a8.5 8.5 0 1 1-17 0 8.5 8.5 0 0 1 17 0',
 music:'M9 18V5l12-3v13 M9 8l12-3 M9 18a3 3 0 1 1-3-3c1.7 0 3 1.3 3 3 M21 15a3 3 0 1 1-3-3c1.7 0 3 1.3 3 3',
 heart:'M20.8 4.6a5.5 5.5 0 0 0-7.8 0L12 5.7l-1.1-1.1a5.5 5.5 0 0 0-7.8 7.8L12 21l8.8-8.6a5.5 5.5 0 0 0 0-7.8Z',
 list:'M8 6h13 M8 12h13 M8 18h13 M3 6h.01 M3 12h.01 M3 18h.01',
 grid:'M3 3h7v7H3z M14 3h7v7h-7z M3 14h7v7H3z M14 14h7v7h-7z',
 pause:'M6 5h4v14H6z M14 5h4v14h-4z',play:'M8 5v14l11-7Z', next:'M5 5v14l10-7Z M16 5h3v14h-3z', previous:'M19 5v14L9 12Z M5 5h3v14H5z',
 volume:'m11 3-6 5H2v8h3l6 5Z M15 8a6 6 0 0 1 0 8 M18 5a10 10 0 0 1 0 14',
 server:'M3 3h18v7H3z M3 14h18v7H3z M7 6.5h.01 M7 17.5h.01 M11 6.5h6 M11 17.5h6',
 channels:'M4 4h7v6H4z M13 15h7v6h-7z M7 10v8h6 M16 4h4 M18 2v4',
 users:'M16 21v-2a4 4 0 0 0-4-4H6a4 4 0 0 0-4 4v2 M13 6a4 4 0 1 1-8 0 4 4 0 0 1 8 0 M17 3a4 4 0 0 1 0 8 M22 21v-2a4 4 0 0 0-3-3.9',
 shield:'m12 2 9 4v6c0 5-9 10-9 10S3 17 3 12V6Z m-4 10 3 3 5-6',
 folder:'M3 7V4h6l2 3h10v13H3Z', history:'M3 11a9 9 0 1 1 2.6 7 M3 3v8h8 M12 7v5l3 2',
 message:'M21 3H3v14h4v5l6-5h8Z M7 7h10 M7 11h6',
 link:'m10 13 4-4 M8 15l-2 2a3 3 0 0 1-4-4l5-5a3 3 0 0 1 4 0 M16 9l2-2a3 3 0 0 0-4-4l-5 5a3 3 0 0 0 0 4',
 'arrow-up':'M12 19V5 m-6 6 6-6 6 6','arrow-down':'M12 5v14 m-6-6 6 6 6-6',arrow:'M5 12h14 m-6-6 6 6-6 6', close:'m6 6 12 12 M18 6 6 18', plus:'M12 5v14 M5 12h14',
 refresh:'M3 11a9 9 0 0 1 15-6l3 3 M21 3v5h-5 M21 13a9 9 0 0 1-15 6l-3-3 M3 21v-5h5',
 headphones:'M3 14v-3a9 9 0 0 1 18 0v3 M3 12h4v9H3z M17 12h4v9h-4z',
 menu:'M3 6h18 M3 12h18 M3 18h18', logout:'M9 3H3v18h6 M8 12h13 m-4-4 4 4-4 4', check:'m4 12 5 5L20 6',clock:'M12 8v4l3 2 M22 12a10 10 0 1 1-20 0 10 10 0 0 1 20 0'
}
</script>
<template><svg :width="size||20" :height="size||20" viewBox="0 0 24 24" :fill="mediaIcons.has(name)?'currentColor':'none'" :stroke="mediaIcons.has(name)?'none':'currentColor'" stroke-width="1.65" stroke-linecap="round" stroke-linejoin="round" aria-hidden="true"><path :d="paths[name]||paths.music" /></svg></template>
