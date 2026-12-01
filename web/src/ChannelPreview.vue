<script setup lang="ts">
import {onUnmounted,ref,watch} from 'vue'
const props=defineProps<{botId:string}>()
const emit=defineEmits<{change:[enabled:boolean],error:[message:string]}>()
const audio=ref<HTMLAudioElement>(),enabled=ref(false),error=ref('')
let generation=0
function stop(){generation++;enabled.value=false;const player=audio.value;if(player){player.pause();player.removeAttribute('src');player.load()}}
async function toggle(){
 if(enabled.value){stop();return}
 const player=audio.value;if(!player||!props.botId)return
 error.value=''
 if(!player.canPlayType('audio/ogg; codecs="opus"')){error.value='此浏览器不支持频道监听，请使用新版 Chrome、Edge 或 Firefox。';return}
 const current=++generation;enabled.value=true;
 player.volume=1;player.src=`/api/bots/${encodeURIComponent(props.botId)}/preview?t=${Date.now()}`
 try{await player.play()}catch(e){if(current===generation&&enabled.value){stop();error.value='无法开始监听，请检查频道连接和权限后重试。'}}
}
function failed(){if(enabled.value){stop();error.value='监听连接已结束，请重新开启。'}}
watch(()=>props.botId,()=>{stop();error.value=''})
watch(error,value=>{if(value)emit('error',value)})
watch(enabled,value=>emit('change',value))
onUnmounted(stop)
defineExpose({toggle,stop})
</script>
<template><audio ref="audio" preload="none" @error="failed" @ended="failed"></audio></template>
