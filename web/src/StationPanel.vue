<script setup lang="ts">
import {computed,onMounted,onUnmounted,ref,watch} from 'vue'
import {api,musicSource,type Server} from './api'
import Icon from './Icon.vue'
import CoverImage from './CoverImage.vue'
import ChannelPreview from './ChannelPreview.vue'
type Track={reference:{provider:string,kind:string,id:string},title:string,artists:string[]|null,album:string,cover:string,duration_ms:number}
type QueueTrack={id:string,track:Track,requested_by:string}
type Playback={duration_ms?:number,radio_wait_ms?:number,stage?:string,incoming?:QueueTrack,preloads?:{title:string,state:string,stage?:string}[],skipped?:{title:string,reason:string}[],preload?:{title:string,state:string},actual_source?:Track,state:string,paused:boolean,volume:number,mode:string,current:QueueTrack|null,queue:QueueTrack[],total:number,position_ms:number,error?:string}
type Bot={id:string,name:string,server_id:string,channel_id:number,status:{state:string,channel_id?:number}}
const props=defineProps<{server?:Server,open:boolean}>()
const emit=defineEmits<{update:[value:{playback:Playback|null,bot:Bot|null,canControl:boolean,canRequest:boolean,previewEnabled:boolean,busy:boolean}],manage:[],close:[],inspect:[track:Track],unauthorized:[message:string],notice:[message:string]}>()
const skippedDialog=ref<HTMLDialogElement>()
const preview=ref<InstanceType<typeof ChannelPreview>>(),previewEnabled=ref(false)
const bots=ref<Bot[]>([]),selected=ref(''),playback=ref<Playback|null>(null),canRequest=ref(false),canControl=ref(false),busy=ref(false),dragged=ref(''),dropTarget=ref(''),error=ref(''),offset=ref(0)
const available=computed(()=>bots.value.filter(b=>b.server_id===props.server?.id)),bot=computed(()=>available.value.find(b=>b.id===selected.value)||null)
watch(busy,publish)
const channelNames=ref<Record<string,string>>({})
let channelRequest:AbortController|undefined
function botLabel(b:Bot){const name=channelNames.value[String(b.status.channel_id||b.channel_id)];return name?`${b.name} · ${name}`:b.name}
watch(()=>props.server?.id,async id=>{channelRequest?.abort();channelNames.value={};if(!id)return;const controller=new AbortController();channelRequest=controller;try{const rows=await api<{value:string,label:string}[]>(`/servers/${id}/options/channels`,'GET',undefined,controller.signal);if(channelRequest===controller)channelNames.value=Object.fromEntries(rows.map(c=>[c.value,c.label]))}catch(e){report(e)}},{immediate:true})
const labels:Record<string,string>={idle:'等待点歌',waiting:'等待播放资源',preparing:'正在准备音频',playing:'正在播放'}
let alive=true,timer:ReturnType<typeof setTimeout>|undefined,request:AbortController|undefined,ticks=0
function report(e:any){if(e.name==='AbortError')return;error.value=e.message;if(!props.open)emit('notice',e.message);if(e.status===401)emit('unauthorized',e.message)}
function publish(){emit('update',{playback:playback.value,bot:bot.value,canControl:canControl.value,canRequest:canRequest.value,previewEnabled:previewEnabled.value,busy:busy.value})}
function clock(ms:number){return `${Math.floor(ms/60000)}:${String(Math.floor(ms/1000)%60).padStart(2,'0')}`}
async function withdraw(){if(!bot.value)return;busy.value=true;try{const result=await api<{removed:number}>(`/bots/${bot.value.id}/queue/mine`,'DELETE');emit('notice',`已撤回自己的 ${result.removed} 项待播内容；当前播放及已开始衔接的内容保留`);await refresh()}catch(e){report(e)}finally{busy.value=false}}
async function refresh(){if(!alive)return;request?.abort();const controller=new AbortController();request=controller;const timeout=setTimeout(()=>controller.abort(),15000);try{
 if(ticks++%5===0||!bots.value.length){const rows=await api<Bot[]>('/bots','GET',undefined,controller.signal);if(request!==controller)return;bots.value=rows}
 if(!available.value.some(b=>b.id===selected.value))selected.value=available.value.find(b=>b.status.state==='connected')?.id||available.value[0]?.id||''
 if(!selected.value){playback.value=null;canRequest.value=false;canControl.value=false;publish();return}
 const id=selected.value,data=await api<any>(`/bots/${id}/playback?offset=${offset.value}`,'GET',undefined,controller.signal);if(id!==selected.value||request!==controller)return
 if(data.playback.total>0&&offset.value>=data.playback.total){offset.value=Math.floor((data.playback.total-1)/100)*100;return refresh()}playback.value=data.playback;error.value='';canRequest.value=data.can_request;canControl.value=data.can_control;publish()
 }catch(e){report(e)}finally{clearTimeout(timeout)}}
async function poll(){if(!document.hidden)await refresh();if(alive)timer=setTimeout(poll,1000)}
async function choose(){offset.value=0;playback.value=null;canControl.value=false;canRequest.value=false;publish();await refresh()}
async function command(action:string,data:Record<string,unknown>={}){if(!selected.value||busy.value)return;busy.value=true;error.value='';try{await api(`/bots/${selected.value}/playback`,'POST',{action,...data});await refresh()}catch(e){report(e)}finally{busy.value=false}}
async function enqueue(body:unknown){if(!selected.value||bot.value?.status.state!=='connected'){error.value='请先选择并连接一个频道机器人';emit('notice',error.value);return};if(!canRequest.value){error.value='没有此频道的点歌权限';emit('notice',error.value);return};if(busy.value)return;busy.value=true;error.value='';try{const result=await api<any>(`/bots/${selected.value}/queue`,'POST',body);emit('notice',`已加入 ${result.added} 项内容到「${bot.value?.name}」${playback.value?.paused?'；频道已暂停，请点击继续播放':''}`);offset.value=0;await refresh()}catch(e){report(e)}finally{busy.value=false}}
function move(item:QueueTrack,target:QueueTrack){if(item.id!==target.id)command('move',{track_id:item.id,target_id:target.id})}
function drop(target:QueueTrack){const id=dragged.value;dragged.value='';dropTarget.value='';if(id&&id!==target.id)command('move',{track_id:id,target_id:target.id})}
async function page(delta:number){offset.value=Math.max(0,offset.value+delta*100);await refresh()}
watch(()=>props.server?.id,()=>{selected.value='';ticks=0;choose()})
watch(()=>props.open,open=>{if(open)requestAnimationFrame(()=>document.querySelector<HTMLButtonElement>('#queue-window header button')?.focus())})
onMounted(poll);onUnmounted(()=>{alive=false;clearTimeout(timer);request?.abort();channelRequest?.abort()})
defineExpose({command,enqueue,togglePreview:()=>preview.value?.toggle(),stopPreview:()=>preview.value?.stop()})
</script>
<template>
 <Teleport to="#station-switcher">
 <label class="station-switcher"><span>当前机器人</span><select aria-label="当前机器人" v-model="selected" :title="bot?botLabel(bot):'暂无音乐机器人'" :disabled="busy||!available.length" @change="choose"><option v-if="!available.length" value="">暂无音乐机器人</option><option v-for="b in available" :key="b.id" :value="b.id">{{botLabel(b)}} · {{b.status.state==='connected'?'已连接':b.status.state==='reconnecting'?'自动重连中':'未连接'}}</option></select></label>
 </Teleport>
 <ChannelPreview ref="preview" :bot-id="bot?.status.state==='connected'&&playback?selected:''" @change="previewEnabled=$event;publish()" @error="emit('notice',$event)"/>
 <div v-show="open" id="queue-window" class="queue-window" role="dialog" aria-modal="false" aria-label="播放队列" @keydown.esc.stop.prevent="emit('close')">
 <aside class="station-panel" aria-label="频道播放队列"><header><h2>播放队列 <small>{{playback?.total||0}}</small></h2><span class="queue-header-actions"><button aria-label="管理音乐机器人" @click="emit('manage')"><Icon name="server" :size="18"/></button><button aria-label="关闭播放队列" @click="emit('close')"><Icon name="close" :size="18"/></button></span></header>
 <p v-if="bot" class="queue-bot">{{botLabel(bot)}}</p>
 <p v-if="error" class="error" role="alert">{{error}}<button aria-label="关闭播放错误" @click="error=''">×</button></p>
 <template v-if="playback">
 <p class="station-state" role="status">{{bot?.status.state==='reconnecting'?'网络中断，正在自动恢复':bot?.status.state!=='connected'?'机器人未连接':playback.paused?'已暂停':(['preparing','waiting'].includes(playback.state)?playback.stage:'')||labels[playback.state]||playback.state}}</p><p v-if="playback.error" class="error">{{playback.error}}</p>
 <div v-if="playback.current" class="queue-current"><button class="track-title" @click="emit('inspect',playback.current.track)"><span class="track-cover"><Icon name="music"/><CoverImage v-if="playback.current.track.cover" :src="playback.current.track.cover" alt="" referrerpolicy="no-referrer"/></span><span><strong :title="playback.current.track.title">{{playback.current.track.title}}</strong><small>{{playback.current.track.artists?.join(' / ')}} · {{playback.current.requested_by}} 点播</small></span></button><a v-if="playback.actual_source" :href="musicSource(playback.actual_source.reference)[1]" target="_blank" rel="noopener noreferrer" class="actual-source">实际音源：{{musicSource(playback.actual_source.reference)[0]}}</a></div>
 <div class="station-queue-heading"><h3>接下来</h3><div><button v-if="canRequest&&playback.total" :disabled="busy" @click="withdraw">撤回我的点播</button><button v-if="canControl&&playback.total" :disabled="busy" @click="command('clear')">清空</button></div></div>
 <p v-if="playback.incoming" class="preload-status" role="status">即将衔接 · {{playback.incoming.track.title}}</p>
 <div class="station-queue"><article v-for="(item,i) in playback.queue" :key="item.id" :class="{dropping:dropTarget===item.id}" :draggable="canControl&&!busy&&bot?.status.state==='connected'" @dragstart="dragged=item.id;$event.dataTransfer?.setData('text/plain',item.id)" @dragover.prevent="dropTarget=item.id" @drop.prevent="drop(item)" @dragend="dragged='';dropTarget=''"><button class="track-title" @click="emit('inspect',item.track)"><span class="track-cover"><Icon name="music"/><CoverImage v-if="item.track.cover" :src="item.track.cover" alt="" loading="lazy" referrerpolicy="no-referrer"/></span><span><strong :title="item.track.title">{{item.track.title}}</strong><small :title="(item.track.artists?.join(' / ')||'未知歌手')+' · '+item.requested_by+' 点播'">{{item.track.artists?.join(' / ')||'未知歌手'}} · {{item.requested_by}} 点播</small></span></button><div v-if="canControl" class="station-item-actions"><button :disabled="busy" :aria-label="'立即播放 '+item.track.title" title="抢播（立即播放）" @click="command('play_now',{track_id:item.id})"><Icon name="play" :size="15"/></button><button :disabled="busy||offset+i===0" :aria-label="'上移待播歌曲 '+item.track.title" @click="i?move(item,playback.queue[i-1]!):command('move',{track_id:item.id,position:offset+i-1})" title="上移"><Icon name="arrow-up" :size="16"/></button><button :disabled="busy||offset+i>=playback.total-1" :aria-label="'下移待播歌曲 '+item.track.title" @click="i<playback.queue.length-1?move(item,playback.queue[i+1]!):command('move',{track_id:item.id,position:offset+i+1})" title="下移"><Icon name="arrow-down" :size="16"/></button><button :disabled="busy" :aria-label="'移除待播歌曲 '+item.track.title" @click="command('remove',{track_id:item.id})" title="移除待播歌曲"><Icon name="close" :size="16"/></button></div></article></div>
 <p v-if="!playback.queue.length" class="muted">搜索音乐或选择歌单，加入此队列。</p>
 <div v-if="playback.total>100" class="music-pagination"><span>{{offset+1}}–{{Math.min(offset+100,playback.total)}}</span><button :disabled="offset===0||busy" @click="page(-1)">上一页</button><button :disabled="offset+100>=playback.total||busy" @click="page(1)">下一页</button></div>
 <div class="queue-footer"><details class="queue-rules"><summary>播放说明{{playback.preloads?.length?' · 预载 '+playback.preloads.length+' 首':''}}</summary><p>歌曲优先于视频，视频优先于广播；同类按用户轮流播放。</p><p v-if="playback.radio_wait_ms">电台最多再播 {{clock(playback.radio_wait_ms)}} 后让位。</p><p v-for="(item,i) in playback.preloads" :key="i">{{({ready:'已准备',preparing:'预载中',waiting:'等待',failed:'不可播放'} as Record<string,string>)[item.state]}} · {{item.title}}</p></details><button v-if="playback.skipped?.length" @click="skippedDialog?.showModal()">跳过记录 {{playback.skipped.length}}</button></div>
<dialog ref="skippedDialog" aria-label="歌曲跳过记录"><form method="dialog"><header class="dialog-heading"><h2>跳过记录（最近 20 首）</h2><button aria-label="关闭跳过记录">×</button></header><div class="dialog-body"><p v-for="(item,i) in playback.skipped" :key="i"><strong>{{item.title}}</strong><br>{{item.reason}}</p></div><footer class="dialog-footer"><button>关闭</button></footer></form></dialog>
 </template><div v-else class="station-empty"><h3>尚无播放频道</h3><p>连接一个机器人即可开始点歌。</p><button class="secondary" @click="emit('manage')">管理音乐机器人</button></div>
 </aside></div>
</template>
