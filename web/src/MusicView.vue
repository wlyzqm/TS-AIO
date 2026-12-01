<script setup lang="ts">
import {computed,nextTick,onMounted,onUnmounted,ref,watch} from 'vue'
import {api,type Server} from './api'
import Icon from './Icon.vue'
import CoverImage from './CoverImage.vue'
import PlaybackSeek from './PlaybackSeek.vue'
import PlaylistLibrary from './PlaylistLibrary.vue'
import StationPanel from './StationPanel.vue'
type Track={reference:{provider:string,kind:string,id:string},title:string,artists:string[]|null,album:string,cover:string,duration_ms:number}
const props=defineProps<{page:string,server?:Server,canConnect:boolean}>()
const emit=defineEmits<{navigate:[page:string],unauthorized:[message:string]}>()
const sources=[{id:'auto',name:'自动选择',letter:'A',color:'#dfae76'},{id:'radio',name:'广播电台',letter:'R',color:'#91d9b1'},{id:'bilibili',name:'B站视频',letter:'B',color:'#81b9e2'},{id:'bandcamp',name:'Bandcamp',letter:'B',color:'#91d9b1'},{id:'kuwo',name:'酷我音乐',letter:'K',color:'#edd477'},{id:'qq',name:'QQ 音乐',letter:'Q',color:'#91d9b1'},{id:'kugou',name:'酷狗音乐',letter:'G',color:'#81b9e2'},{id:'youtube',name:'YouTube',letter:'Y',color:'#f08680'},{id:'youtube_music',name:'YouTube Music',letter:'M',color:'#f08680'},{id:'soundcloud',name:'SoundCloud',letter:'S',color:'#edb477'},{id:'spotify',name:'Spotify',letter:'S',color:'#91d9b1'}]
const access:Record<string,{label:string,note:string}>={
 auto:{label:'按设置顺序寻找音源',note:'依照「设置 → 音源与回退」依次搜索。歌曲无法播放时，继续按该顺序寻找匹配版本；实际播放来源可在队列中查看。'},
 radio:{label:'电台名称搜索',note:'留空查看常用台。直播不支持暂停或跳转；歌曲与视频优先播放。'},
 bilibili:{label:'公开内容 · BV点播',note:'支持 BV 号、视频链接、分 P 和公开合集；可由管理员扫码登录以改善访问稳定性；会员限定内容仍需对应权益。合集最多 2000 条。'},
 bandcamp:{label:'公开歌曲 / 专辑链接',note:'粘贴 Bandcamp 歌曲或专辑链接；公开音频可尝试完整播放，购买下载权益未接入。'},
 kuwo:{label:'部分可匿名播放',note:'公开曲目可尝试匿名完整音频；登录、会员或版权限定曲目当前不可用。'},
 qq:{label:'部分可匿名播放',note:'部分公开曲目可匿名完整播放；管理员可使用手机 QQ 扫码，会员和数字专辑仍需对应权益。'},
 kugou:{label:'部分可匿名播放',note:'部分公开曲目可匿名完整播放；管理员可使用酷狗 App 扫码，会员、付费曲目仍需对应权益。'},
 youtube:{label:'公开内容可匿名尝试',note:'年龄、私人和会员限定内容需要相应账号权限，当前不可用；反机器人验证和网络限制也可能阻止公开内容。'},
 youtube_music:{label:'公开内容可匿名尝试',note:'使用 YouTube 提取链路；需要登录或会员权限的内容当前不可用，网络和反机器人验证也会影响播放。'},
 soundcloud:{label:'公开内容可匿名尝试',note:'公开完整音频可匿名尝试；私密、订阅限定内容当前不可用。仅返回 HLS 的歌曲暂不支持，属于格式限制。'},
 spotify:{label:'元数据 · 跨平台匹配',note:'读取歌曲信息，按照「设置 → 音源与回退」中的 Spotify 顺序匹配对应版本。实际音频来自匹配平台；未找到对应版本时无法播放。'}
}

const provider=ref('auto'),query=ref(''),searched=ref(''),collectionTitle=ref(''),results=ref<Track[]>([]),library=ref<Track[]>([]),bilibiliKind=ref('track'),radioRegion=ref('all')
const busy=ref(false),libraryBusy=ref(true),error=ref(''),notice=ref(''),pageNumber=ref(1),libraryPage=ref(1),isLink=ref(false),layout=ref('list')
const playlistLibrary=ref<InstanceType<typeof PlaylistLibrary>>(),libraryTab=ref('playlists')
const inspector=ref<HTMLDialogElement>(),selected=ref<Track|null>(null),saving=ref(new Set<string>())
const station=ref<InstanceType<typeof StationPanel>>(),stationState=ref<any>({playback:null,bot:null,canControl:false}),queueOpen=ref(false)
const nowPlaying=computed<Track|null>(()=>stationState.value.playback?.current?.track||null)
const playbackDuration=computed(()=>stationState.value.playback?.duration_ms||stationState.value.playback?.actual_source?.duration_ms||nowPlaying.value?.duration_ms||0)
const connectedBot=computed(()=>stationState.value.bot?.status.state==='connected'?stationState.value.bot:null)
const volumeDraft=ref(50),adjustingVolume=ref(false)
const controlDisabled=computed(()=>!connectedBot.value||!stationState.value.canControl||stationState.value.busy)
const modeLabels:Record<string,string>={sequential:'顺序播放',repeat_all:'列表循环',repeat_one:'单曲循环',shuffle:'随机播放'}
watch(()=>stationState.value.playback?.volume,value=>{if(!adjustingVolume.value&&value!=null)volumeDraft.value=value})
function cycleMode(){const modes=Object.keys(modeLabels);station.value?.command('mode',{mode:modes[(modes.indexOf(stationState.value.playback?.mode)+1)%modes.length]})}
function commitVolume(){adjustingVolume.value=false;station.value?.command('volume',{volume:volumeDraft.value})}
function showQueue(){queueOpen.value=!queueOpen.value}
function closeQueue(){queueOpen.value=false;nextTick(()=>document.getElementById('queue-toggle')?.focus())}
function togglePreview(){station.value?.togglePreview()}
function enqueueTrack(t:Track){inspector.value?.close();station.value?.enqueue({track:t})}
function enqueuePlaylist(id:string,itemIDs?:string[]){station.value?.enqueue({playlist_id:id,...(itemIDs?{item_ids:itemIDs}:{})})}
let request:AbortController|undefined
const isLibrary=computed(()=>props.page==='library')
const filteredResults=computed(()=>provider.value==='radio'?results.value.filter(t=>radioRegion.value==='all'||((radioRegion.value==='cn')===['中国','China'].includes(t.artists?.[0]||''))):results.value)
const pageSize=computed(()=>!isLibrary.value&&provider.value==='radio'?10:20)
const tracks=computed(()=>isLibrary.value?library.value.slice((libraryPage.value-1)*20,libraryPage.value*20):isLink.value?filteredResults.value.slice((pageNumber.value-1)*pageSize.value,pageNumber.value*pageSize.value):results.value.slice(0,pageSize.value))
const source=computed(()=>sources.find(s=>s.id===provider.value)!)
const heading=computed(()=>isLibrary.value?'收藏的歌曲':collectionTitle.value||(searched.value?`“${searched.value}”`:'搜索音乐'))
const hasMore=computed(()=>isLibrary.value?library.value.length>libraryPage.value*20:isLink.value?filteredResults.value.length>pageNumber.value*pageSize.value:results.value.length===pageSize.value&&pageNumber.value<100)
const chosen=ref(new Map<string,Track>())
const allSelected=computed(()=>tracks.value.length>0&&tracks.value.every(t=>chosen.value.has(key(t))))
function selectPage(checked:boolean){for(const t of tracks.value){if(checked)chosen.value.set(key(t),t);else chosen.value.delete(key(t))}}
function toggleTrack(t:Track){if(chosen.value.has(key(t)))chosen.value.delete(key(t));else chosen.value.set(key(t),t)}
function key(t:Track){return t.reference.provider+':'+t.reference.id}
function sourceName(id:string){return sources.find(s=>s.id===id)?.name||id}
function artist(t:Track){return t.artists?.filter(Boolean).join(' / ')||'未知歌手'}
function duration(ms:number){return ms>0?`${Math.floor(ms/60000)}:${String(Math.floor(ms/1000)%60).padStart(2,'0')}`:'—'}
function saved(t:Track){return library.value.some(s=>key(s)===key(t))}
function report(e:any){if(e.name==='AbortError')return;if(e.status===401)emit('unauthorized',e.message);error.value=e.message||'请求未完成'}
async function loadLibrary(){try{library.value=await api('/music/library')}catch(e){report(e)}finally{libraryBusy.value=false}}
async function search(reset=true){
 const text=query.value.trim();if(!text&&provider.value!=='radio')return
 request?.abort();const controller=new AbortController();request=controller
 busy.value=true;error.value='';notice.value='';if(reset){pageNumber.value=1;chosen.value.clear()}
 results.value=[];searched.value=text;collectionTitle.value='';isLink.value=/^(https?:\/\/|spotify:|BV|season:|series:)/i.test(text);emit('navigate','music')
 try{
  if(provider.value==='radio'&&!isLink.value){
   const data=await api<any[]>('/music/radios?'+new URLSearchParams({q:text}),'GET',undefined,controller.signal);if(request!==controller)return
   results.value=data.map(s=>({reference:{provider:'radio',kind:'track',id:s.id},title:s.name,artists:[s.country,s.language],album:s.tags||'广播直播',cover:'',duration_ms:0}));isLink.value=true;collectionTitle.value=text?`电台 · ${text}`:'常用电台'
  }else if(isLink.value){
   const params=new URLSearchParams({url:text});if(provider.value==='bilibili'){params.set('provider','bilibili');params.set('kind',bilibiliKind.value)}
   const data=await api<any>('/music/resolve?'+params,'GET',undefined,controller.signal);if(request!==controller)return;results.value=data.tracks;collectionTitle.value=data.title
  }else{
   const data=await api<Track[]>('/music/search?'+new URLSearchParams({q:text,provider:provider.value,page:String(pageNumber.value)}),'GET',undefined,controller.signal);if(request===controller)results.value=data
  }
 }catch(e){if(request===controller)report(e)}finally{if(request===controller)busy.value=false}
}
function switchSource(){request?.abort();busy.value=false;results.value=[];chosen.value.clear();searched.value='';collectionTitle.value='';pageNumber.value=1;error.value='';isLink.value=false;if(provider.value==='radio')search()}
async function inspect(t:Track){selected.value=t;await nextTick();inspector.value?.showModal()}
async function favorite(t:Track){const id=key(t);if(saving.value.has(id))return;saving.value.add(id);error.value='';try{
 if(saved(t)){await api(`/music/library/${encodeURIComponent(t.reference.provider)}/${encodeURIComponent(t.reference.id)}`,'DELETE');library.value=library.value.filter(s=>key(s)!==id);libraryPage.value=Math.min(libraryPage.value,Math.max(1,Math.ceil(library.value.length/20)));notice.value='已取消收藏'}
 else{await api('/music/library','PUT',t);library.value.unshift(t);notice.value='已收藏'}
 }catch(e){report(e)}finally{saving.value.delete(id)}}
async function changePage(delta:number){if(isLibrary.value)libraryPage.value+=delta;else{pageNumber.value+=delta;if(!isLink.value)await search(false)}}
async function startSearch(){emit('navigate','music');await nextTick();document.getElementById('music-search')?.focus()}
function saveTracks(items:Track[]){inspector.value?.close();playlistLibrary.value?.add(items)}
watch(isLibrary,()=>chosen.value.clear())
onMounted(loadLibrary)
onUnmounted(()=>request?.abort())
</script>

<template>
 <section class="music-room" :class="{dormant:!['music','library'].includes(page)}">
  <form class="music-search" role="search" @submit.prevent="search()">
   <label class="sr-only" for="music-source">搜索平台</label><select id="music-source" v-model="provider" @change="switchSource"><option v-for="s in sources" :key="s.id" :value="s.id">{{s.name}}</option></select>
   <Icon name="search" :size="18"/><label class="sr-only" for="music-search">搜索歌曲、视频、电台或粘贴链接</label>
   <input id="music-search" v-model="query" name="music-search" :placeholder="provider==='radio'?'搜索电台名称，留空查看常用台':provider==='bilibili'?'BV号、视频或公开合集链接':'搜索歌曲、歌手，或粘贴歌曲 / 歌单链接'" autocomplete="off" :maxlength="provider==='radio'?100:4096">
   <select v-if="provider==='bilibili'" v-model="bilibiliKind" aria-label="B站点播范围"><option value="track">单视频 / 分P</option><option value="playlist">合集 / 全部分P</option></select>
   <select v-if="provider==='radio'" v-model="radioRegion" aria-label="电台地区" @change="pageNumber=1;chosen.clear()"><option value="all">全部地区</option><option value="cn">国内</option><option value="foreign">国外</option></select>
   <button type="submit" class="search-submit" :disabled="busy||(!query.trim()&&provider!=='radio')">{{busy?'搜索中…':'搜索'}}</button>
  </form>
  <div class="music-columns"><div class="music-main">
   <div v-if="isLibrary" class="library-tabs"><button :aria-pressed="libraryTab==='playlists'" @click="libraryTab='playlists'">歌单</button><button :aria-pressed="libraryTab==='favorites'" @click="libraryTab='favorites'">收藏的歌曲</button></div>
   <PlaylistLibrary ref="playlistLibrary" :active="isLibrary&&libraryTab==='playlists'" @inspect="inspect" @search="startSearch" @saved="notice=$event" @enqueue="enqueuePlaylist" @unauthorized="emit('unauthorized',$event)"/>
   <template v-if="!isLibrary||libraryTab==='favorites'">
    <div class="library-heading"><div><h2>{{heading}}</h2><p class="music-subtitle">{{isLibrary?library.length+' 首收藏':results.length?(isLink?filteredResults.length+' 项内容':source.name+' · 第 '+pageNumber+' 页'):'搜索后可多选加入队列，或保存为歌单。'}}</p></div><div class="view-switch" role="group" aria-label="显示方式"><button :aria-pressed="layout==='list'" :class="{active:layout==='list'}" aria-label="列表视图" @click="layout='list'"><Icon name="list" :size="18"/></button><button :aria-pressed="layout==='grid'" :class="{active:layout==='grid'}" aria-label="封面视图" @click="layout='grid'"><Icon name="grid" :size="18"/></button></div></div>
    <details v-if="!isLibrary" class="source-help"><summary>{{source.name}}使用说明</summary><p>{{access[provider]?.note}}</p></details>
    <p v-if="error" class="error" role="alert">{{error}}</p>
    <p v-if="busy||(isLibrary&&libraryBusy)" class="loading-line" role="status">正在读取…</p>
    <template v-else-if="tracks.length">
     <div class="selection-toolbar"><label class="check-label"><input type="checkbox" :checked="allSelected" :indeterminate="tracks.some(t=>chosen.has(key(t)))&&!allSelected" @change="selectPage(($event.target as HTMLInputElement).checked)">全选本页</label><span role="status">已选 {{chosen.size}} 项</span><button class="secondary" :disabled="!chosen.size||!connectedBot||!stationState.canRequest||stationState.busy" @click="station?.enqueue({tracks:[...chosen.values()]})">加入队列</button><button class="secondary" :disabled="!chosen.size" @click="saveTracks([...chosen.values()])">保存到歌单</button><button v-if="chosen.size" @click="chosen.clear()">取消选择</button><button v-if="isLink&&filteredResults.length>tracks.length" :disabled="filteredResults.length>2000" @click="filteredResults.forEach(t=>chosen.set(key(t),t))">选择全部 {{filteredResults.length}} 项</button></div>
     <div v-if="layout==='grid'" class="album-grid"><article v-for="t in tracks" :key="key(t)" class="album-card" :class="{selected:chosen.has(key(t))}"><label class="album-select"><input type="checkbox" :checked="chosen.has(key(t))" :aria-label="'选择 '+t.title" @change="toggleTrack(t)"></label><button class="cover-button" @click="inspect(t)" :aria-label="'查看 '+t.title"><div class="cover-placeholder"><Icon name="music" :size="40"/></div><CoverImage v-if="t.cover" :src="t.cover" alt="" loading="lazy" referrerpolicy="no-referrer"/></button><div class="album-card-info"><button @click="inspect(t)"><strong :title="t.title">{{t.title}}</strong><span :title="artist(t)">{{artist(t)}}</span></button><button class="favorite" :class="{saved:saved(t)}" :disabled="saving.has(key(t))" :aria-pressed="saved(t)" :aria-label="(saved(t)?'取消收藏 ':'收藏 ')+t.title" @click="favorite(t)"><Icon name="heart" :size="18"/></button></div><small>{{sourceName(t.reference.provider)}}</small></article></div>
     <div v-else class="track-list"><div class="track-list-head"><span></span><span>名称 / 作者</span><span class="track-album">专辑 / 分类</span><span class="track-time">时长</span><span>操作</span></div>
      <article v-for="t in tracks" :key="key(t)" class="track-row" :class="{selected:chosen.has(key(t))}"><label class="track-select"><input type="checkbox" :checked="chosen.has(key(t))" :aria-label="'选择 '+t.title" @change="toggleTrack(t)"></label><button class="track-title" @click="inspect(t)"><span class="track-cover"><Icon name="music"/><CoverImage v-if="t.cover" :src="t.cover" alt="" loading="lazy" referrerpolicy="no-referrer"/></span><span><strong :title="t.title">{{t.title}}</strong><small>{{artist(t)}} <span class="track-provider">· {{sourceName(t.reference.provider)}}</span></small></span></button><span class="track-album" :title="t.album">{{t.album||'—'}}</span><span class="track-time">{{t.reference.provider==='radio'?'直播':duration(t.duration_ms)}}</span><div class="track-actions"><button :disabled="!connectedBot||!stationState.canRequest||stationState.busy" :aria-label="'加入队列 '+t.title" title="加入队列" @click="enqueueTrack(t)"><Icon name="plus" :size="18"/></button><button class="favorite" :class="{saved:saved(t)}" :disabled="saving.has(key(t))" :aria-pressed="saved(t)" :aria-label="(saved(t)?'取消收藏 ':'收藏 ')+t.title" @click="favorite(t)"><Icon name="heart" :size="18"/></button></div></article>
     </div>
     <div class="music-pagination"><span>第 {{isLibrary?libraryPage:pageNumber}} 页 · {{tracks.length}} 项</span><button :disabled="(isLibrary?libraryPage:pageNumber)<=1" @click="changePage(-1)">上一页</button><button :disabled="!hasMore" @click="changePage(1)">下一页</button></div>
    </template>
    <div v-else-if="!error" class="library-empty"><Icon :name="isLibrary?'heart':'search'" :size="26"/><h3>{{isLibrary?'还没有收藏':searched?'没有找到匹配内容':'输入名称或分享链接'}}</h3><p>{{isLibrary?'点击歌曲旁的爱心即可收藏。':searched?'试试其他关键词或平台。':'选择音乐平台、B站视频或广播电台，使用同一个搜索框。'}}</p><button v-if="isLibrary" class="secondary" @click="startSearch">搜索音乐</button></div>
   </template>
  </div></div>
 </section>
 <Teleport defer to=".console">
  <div v-if="notice" class="playback-notice" role="status">{{notice}}<button @click="notice=''" aria-label="关闭提示"><Icon name="close" :size="16"/></button></div>
  <StationPanel ref="station" :open="queueOpen" :server="server" @close="closeQueue" @update="stationState=$event" @manage="emit('navigate','bots')" @inspect="inspect" @unauthorized="emit('unauthorized',$event)" @notice="notice=$event"/>
  <dialog ref="inspector" class="song-dialog" aria-label="歌曲详情"><header class="dialog-heading"><h2>歌曲详情</h2><button aria-label="关闭歌曲详情" @click="inspector?.close()"><Icon name="close"/></button></header><div v-if="selected" class="dialog-body"><div class="song-summary"><span class="track-cover"><Icon name="music"/><CoverImage v-if="selected.cover" :src="selected.cover" alt="" referrerpolicy="no-referrer"/></span><div><h3>{{selected.title}}</h3><p>{{artist(selected)}}</p></div></div><dl class="detail-list"><dt>专辑 / 分类</dt><dd>{{selected.album||'—'}}</dd><dt>平台</dt><dd>{{sourceName(selected.reference.provider)}}</dd><dt>时长</dt><dd>{{duration(selected.duration_ms)}}</dd></dl></div><footer v-if="selected" class="dialog-footer"><button class="secondary favorite-action" :class="{saved:saved(selected)}" :disabled="saving.has(key(selected))" :aria-pressed="saved(selected)" @click="favorite(selected)"><Icon name="heart" :size="16"/>{{saved(selected)?'取消收藏':'收藏歌曲'}}</button><button class="secondary" @click="saveTracks([selected])">添加到歌单</button><button class="primary" :disabled="!connectedBot||!stationState.canRequest||stationState.busy" @click="enqueueTrack(selected)">加入队列</button></footer></dialog>
  <footer class="player-dock" aria-label="播放状态"><button class="dock-track" @click="nowPlaying?inspect(nowPlaying):startSearch()"><span class="dock-cover"><Icon name="music"/><CoverImage v-if="nowPlaying?.cover" :src="nowPlaying.cover" alt="" referrerpolicy="no-referrer"/></span><span><strong :title="nowPlaying?.title">{{nowPlaying?.title||'还没有正在播放的音乐'}}</strong><small>{{nowPlaying?(['preparing','waiting'].includes(stationState.playback?.state)?(stationState.playback?.stage||'正在准备音频…'):artist(nowPlaying)):'选择歌曲或歌单，加入频道队列。'}}</small></span></button><div class="dock-transport" aria-label="播放控制"><div><button :disabled="controlDisabled" :title="modeLabels[stationState.playback?.mode]||'顺序播放'" :aria-label="'切换播放顺序，当前'+(modeLabels[stationState.playback?.mode]||'顺序播放')" @click="cycleMode"><Icon :name="stationState.playback?.mode==='shuffle'?'shuffle':stationState.playback?.mode==='sequential'?'list':'repeat'" :size="18"/><span v-if="stationState.playback?.mode==='repeat_one'" class="repeat-one">1</span></button><button :disabled="controlDisabled||!stationState.playback?.can_previous" aria-label="上一首" title="上一首" @click="station?.command('previous')"><Icon name="previous" :size="18"/></button><button class="play-button" :disabled="controlDisabled||!nowPlaying||nowPlaying.reference.provider==='radio'||(stationState.playback?.state!=='playing'&&!stationState.playback?.paused)" :aria-label="stationState.playback?.paused?'继续播放':'暂停播放'" @click="station?.command(stationState.playback?.paused?'resume':'pause')"><Icon :name="stationState.playback?.paused?'play':'pause'" :size="18"/></button><button :disabled="controlDisabled||!nowPlaying" aria-label="下一首" @click="station?.command('next')"><Icon name="next" :size="18"/></button></div><div class="dock-progress"><span>{{stationState.playback?.position_ms?duration(stationState.playback.position_ms):'0:00'}}</span><PlaybackSeek :key="stationState.playback?.current?.id||''" :position="stationState.playback?.position_ms||0" :duration="playbackDuration" :track-id="stationState.playback?.current?.id||''" :disabled="controlDisabled||stationState.playback?.state!=='playing'||nowPlaying?.reference.provider==='radio'" @seek="(position_ms,track_id)=>station?.command('seek',{position_ms,track_id})"/><span>{{nowPlaying?.reference.provider==='radio'?'直播':playbackDuration?duration(playbackDuration):'0:00'}}</span></div></div><div class="dock-output"><button class="dock-stop" :disabled="controlDisabled||(!nowPlaying&&!stationState.playback?.total)" aria-label="停止播放并清空队列" title="停止播放并清空队列" @click="station?.command('stop')"><Icon name="stop" :size="17"/></button><button title="打开播放队列" aria-label="打开播放队列" class="dock-queue-toggle" id="queue-toggle" aria-controls="queue-window" :aria-expanded="queueOpen" @click="showQueue"><Icon name="list" :size="18"/><span class="queue-count">{{stationState.playback?.total||0}}</span></button><label class="dock-volume"><Icon name="volume" :size="18"/><input type="range" min="0" max="100" step="1" :value="volumeDraft" :disabled="controlDisabled" aria-label="频道播放音量" :aria-valuetext="volumeDraft+'%'" @pointerdown="adjustingVolume=true" @input="adjustingVolume=true;volumeDraft=Number(($event.target as HTMLInputElement).value)" @change="commitVolume" @blur="adjustingVolume=false"><span>{{volumeDraft}}%</span></label><button class="dock-preview-toggle" :aria-label="stationState.previewEnabled?'停止本机监听':'本机监听所选频道'" :disabled="!connectedBot" :aria-pressed="!!stationState.previewEnabled" @click="togglePreview"><Icon name="headphones" :size="18"/><span>{{stationState.previewEnabled?'停止监听':'监听'}}</span></button><div><strong>{{connectedBot?.name||'未连接播放频道'}}</strong><small>{{connectedBot?(stationState.playback?.paused?'已暂停':nowPlaying?'频道点歌台':'已连接 · 等待点歌'):'前往音乐机器人设置频道'}}</small></div></div></footer>
 </Teleport>
</template>
