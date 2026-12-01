<script setup lang="ts">
import {computed,nextTick,onUnmounted,ref,watch} from 'vue'
import {api,type Command} from './api'
type Member=Record<string,string>
type Channel={value:string,label:string,parent?:string}
const props=defineProps<{server:string,commands:Command[],revision:number}>()
const emit=defineEmits<{command:[name:string,preset:Record<string,string>],unauthorized:[message:string]}>()
const deleting=ref(''),checked=ref<string[]>([]),bulkNotice=ref('')
const tab=ref('online'),members=ref<Member[]>([]),channels=ref<Channel[]>([]),search=ref(''),page=ref(0),hasNext=ref(false),loading=ref(false),error=ref('')
const selected=ref<Member|null>(null),detail=ref<Member>({}),description=ref(''),detailsBusy=ref(false),saving=ref(false),detailError=ref(''),notice=ref(''),dialog=ref<HTMLDialogElement|null>(null)
let listRequest:AbortController|undefined,detailRequest:AbortController|undefined
const has=(name:string)=>props.commands.some(c=>c.name===name)
const filtered=computed(()=>members.value.filter(m=>m.client_nickname?.toLocaleLowerCase().includes(search.value.toLocaleLowerCase())))
const fields:Record<string,string>={client_description:'用户描述',client_created:'首次连接',client_lastconnected:'最近连接',client_totalconnections:'累计连接次数',client_platform:'系统',client_version:'客户端版本',client_away_message:'离开消息',client_lastip:'最近连接地址',connection_client_ip:'连接地址',client_unique_identifier:'身份标识'}
function display(key:string,v:string){if(!v)return '—';if(['client_created','client_lastconnected'].includes(key))return Number(v)>0?new Date(Number(v)*1000).toLocaleString():'—';return v}
function channelName(cid:string){const parts:string[]=[],seen=new Set<string>();let id=cid;while(id&&id!=='0'&&!seen.has(id)){seen.add(id);const c=channels.value.find(c=>c.value===id);if(!c)break;parts.unshift(c.label);id=c.parent||''}return parts.join(' / ')||'频道信息不可用'}
function status(m:Member){return [m.client_away==='1'?'暂时离开':'在线',m.client_input_muted==='1'?'麦克风已静音':'',m.client_output_muted==='1'?'扬声器已静音':''].filter(Boolean).join(' · ')}
function failure(e:any){if(e.status===401)emit('unauthorized',e.message);return e.message||'读取失败'}
function command(name:string,params:Member,signal?:AbortSignal){return api<{rows:Member[]}>(`/servers/${props.server}/commands/${name}`,'POST',{params},signal)}
async function load(){
 checked.value=[];listRequest?.abort();const request=new AbortController();listRequest=request;loading.value=true;error.value='';members.value=[];hasNext.value=false
 if(tab.value==='identities'&&!has('clientdblist'))tab.value='online'
 try{
  const [data,names]=await Promise.all([command(tab.value==='online'?'clientlist':'clientdblist',tab.value==='online'?{}:{start:String(page.value*100),duration:'100'},request.signal),api<Channel[]>(`/servers/${props.server}/options/channels`,'GET',undefined,request.signal)])
  if(request.signal.aborted)return;members.value=tab.value==='online'?data.rows.filter(m=>m.client_type!=='1'):data.rows;channels.value=names;hasNext.value=tab.value==='identities'&&data.rows.length===100
 }catch(e){if(!request.signal.aborted)error.value=failure(e)}finally{if(!request.signal.aborted)loading.value=false}
}
function changeTab(value:string){tab.value=value;page.value=0;search.value='';load()}
function turn(delta:number){page.value+=delta;search.value='';load()}
function close(){if(!saving.value)dialog.value?.close()}
function closed(){detailRequest?.abort();selected.value=null;detail.value={};description.value='';notice.value='';detailError.value=''}
async function inspect(member:Member){
 detailRequest?.abort();const request=new AbortController();detailRequest=request;selected.value=member;detail.value={};detailError.value='';notice.value='';detailsBusy.value=true
 await nextTick();dialog.value?.showModal()
 try{const result=await command(tab.value==='online'?'clientinfo':'clientdbinfo',tab.value==='online'?{clid:member.clid!}:{cldbid:member.cldbid!},request.signal);if(request.signal.aborted)return;detail.value=result.rows[0]||{};description.value=detail.value.client_description||''}
 catch(e){if(!request.signal.aborted)detailError.value=failure(e)}finally{if(!request.signal.aborted)detailsBusy.value=false}
}
async function saveDescription(){
 const id=detail.value.client_database_id||selected.value?.cldbid
 if(!id||!has('clientdbedit'))return
 saving.value=true;detailError.value='';notice.value=''
 try{await command('clientdbedit',{cldbid:id,client_description:description.value});detail.value.client_description=description.value;notice.value='用户描述已保存到 TeamSpeak'}catch(e){detailError.value=failure(e)}finally{saving.value=false}
}
async function removeIdentity(member:Member){
 if(deleting.value||!has('clientdbdelete'))return
 if(!window.confirm(`删除「${member.client_nickname||'未命名用户'}」在此服务器保存的身份资料？此操作无法通过面板撤销，也不会封禁用户。在线身份会被拒绝删除。`))return
 deleting.value=member.cldbid||'';error.value=''
 try{await command('clientdbdelete',{cldbid:member.cldbid!,expected_uid:member.client_unique_identifier!});await load()}
 catch(e){error.value=failure(e)}finally{deleting.value=''}
}
async function removeSelected(){
 if(deleting.value||!checked.value.length)return
 const targets=members.value.filter(m=>checked.value.includes(m.cldbid!))
 if(!window.confirm(`删除所选 ${targets.length} 个离线身份资料？无法撤销；在线身份会保留。`))return
 deleting.value='batch';error.value='';bulkNotice.value=''
 let removed=0;const failures:string[]=[];const server=props.server
 try{for(const member of targets){if(props.server!==server)break;try{await command('clientdbdelete',{cldbid:member.cldbid!,expected_uid:member.client_unique_identifier!});removed++}catch(e:any){failures.push(`${member.client_nickname||member.cldbid}：${failure(e)}`);if(e.status===401||e.status===403)break}}
 await load();bulkNotice.value=`已删除 ${removed} 个身份。${failures.length?'未删除：'+failures.join('；'):''}`
 }finally{deleting.value=''}
}
watch(()=>props.revision,load,{immediate:true})
onUnmounted(()=>{listRequest?.abort();detailRequest?.abort()})
</script>

<template>
 <section class="members-view" aria-label="用户与身份">
  <div class="members-toolbar"><div class="tabs" aria-label="用户范围"><button :aria-pressed="tab==='online'" :class="{active:tab==='online'}" @click="changeTab('online')">在线成员</button><button v-if="has('clientdblist')" :aria-pressed="tab==='identities'" :class="{active:tab==='identities'}" @click="changeTab('identities')">全部身份</button></div><label class="member-search">{{tab==='online'?'查找在线成员':'筛选本页昵称'}}<input v-model="search" type="search" placeholder="输入昵称" autocomplete="off"></label></div>
  <p class="muted">{{tab==='online'?'按昵称查看成员，选择用户后可查看详情或管理。':'包含曾连接过服务器的身份，每页最多 100 人。描述会显示在 TeamSpeak 用户资料中。'}}</p>
  <div v-if="tab==='identities'&&has('clientdbdelete')" class="members-toolbar"><label class="check-label"><input type="checkbox" :disabled="!!deleting||loading||!filtered.length" :checked="!!filtered.length&&filtered.every(m=>checked.includes(m.cldbid!))" @change="checked=($event.target as HTMLInputElement).checked?filtered.map(m=>m.cldbid!):[]">选择本页筛选结果</label><button class="danger-text" :disabled="!!deleting||!checked.length" @click="removeSelected">{{deleting==='batch'?'正在批量删除…':'删除所选（'+checked.length+'）'}}</button></div><p v-if="bulkNotice" role="status">{{bulkNotice}}</p>
  <p v-if="error" class="error" role="alert">{{error}} <button @click="load">重试</button></p>
  <p v-if="loading" role="status">正在读取成员…</p>
  <div v-else class="member-list">
   <article v-for="member in filtered" :key="member.clid||member.cldbid" class="member-row" :class="{'with-selection':tab==='identities'&&has('clientdbdelete')}">
    <input v-if="tab==='identities'&&has('clientdbdelete')" v-model="checked" type="checkbox" :value="member.cldbid" :disabled="!!deleting" :aria-label="'选择身份 '+member.client_nickname">
    <div class="member-avatar" aria-hidden="true">{{Array.from(member.client_nickname||'?')[0]}}</div>
    <div class="member-name"><strong>{{member.client_nickname||'未命名用户'}}</strong><span>{{tab==='online'?channelName(member.cid!):'最近连接 · '+display('client_lastconnected',member.client_lastconnected!)}}</span><small v-if="tab==='online'">{{status(member)}}</small></div>
    <div class="member-actions"><button @click="inspect(member)">详情</button><button v-if="tab==='identities'&&has('clientdbdelete')" class="danger-text" :disabled="!!deleting" @click="removeIdentity(member)">{{deleting===member.cldbid?'正在删除…':'删除资料'}}</button><button v-if="tab==='online'&&has('clientedit')" @click="emit('command','clientedit',member)">编辑资料</button><button v-if="tab==='online'&&has('clientmove')" @click="emit('command','clientmove',member)">移动频道</button><button v-if="tab==='online'&&has('clientpoke')" @click="emit('command','clientpoke',member)">戳一戳</button><button v-if="tab==='online'&&has('clientkick')" class="danger-text" @click="emit('command','clientkick',member)">移出</button></div>
   </article>
   <p v-if="!filtered.length&&!error" class="empty-inline">{{search?'本页没有匹配昵称，请调整关键词'+(tab==='identities'?'或翻页查看。':'。'):'当前没有成员记录。'}}</p>
  </div>
  <footer class="member-pagination"><span>{{filtered.length}} 人{{tab==='identities'?' · 第 '+(page+1)+' 页':''}}</span><template v-if="tab==='identities'"><button :disabled="loading||!!deleting||page===0" @click="turn(-1)">上一页</button><button :disabled="loading||!!deleting||!hasNext" @click="turn(1)">下一页</button></template></footer>
  <dialog ref="dialog" aria-labelledby="member-title" @close="closed" @cancel="saving&&$event.preventDefault()"><form @submit.prevent="saveDescription"><header class="dialog-heading"><h2 id="member-title">{{selected?.client_nickname||'成员详情'}}</h2><button type="button" aria-label="关闭成员详情" :disabled="saving" @click="close">×</button></header><div class="dialog-body">
   <p v-if="detailsBusy" role="status">正在读取用户资料…</p><p v-if="detailError" class="error" role="alert">{{detailError}}</p><p v-if="notice" role="status">{{notice}}</p>
   <template v-if="!detailsBusy&&Object.keys(detail).length"><dl class="member-details"><template v-for="(label,key) in fields" :key="key"><template v-if="key in detail&&key!=='client_description'"><dt>{{label}}</dt><dd>{{display(key,detail[key]!)}}</dd></template></template></dl><label v-if="has('clientdbedit')">用户描述<input v-model="description" maxlength="200" :disabled="saving" autocomplete="off"><span class="form-hint">最多 200 字，单行描述；留空可清除。其他成员可在 TS 资料中查看。</span></label><p v-else class="member-description">{{detail.client_description||'暂无用户描述。'}}</p></template>
  </div><footer class="dialog-footer"><button type="button" :disabled="saving" @click="close">关闭</button><button v-if="has('clientdbedit')&&Object.keys(detail).length" class="primary" :disabled="saving||detailsBusy||description===(detail.client_description||'')">{{saving?'正在保存…':'保存描述'}}</button></footer></form></dialog>
 </section>
</template>

<style scoped>
.members-toolbar{display:flex;align-items:end;justify-content:space-between;gap:24px;flex-wrap:wrap;margin-bottom:20px}.members-toolbar .tabs{margin:0}.member-search{width:320px;max-width:100%}.member-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.member-row{display:flex;align-items:center;gap:18px;padding:18px 20px}.member-row+.member-row{border-top:1px solid var(--line)}.member-avatar{width:44px;height:44px;flex-shrink:0;display:grid;place-items:center;border-radius:50%;background:var(--accent-soft);color:var(--accent);font-size:20px}.member-name{flex:1;min-width:0}.member-name strong{display:block;font-size:18px;overflow-wrap:anywhere}.member-name span,.member-name small{display:block;color:var(--muted);margin-top:5px;font-size:15px;overflow-wrap:anywhere}.member-actions{display:flex;gap:8px;flex-wrap:wrap}.member-actions button,.member-pagination button{min-height:44px}.member-pagination{display:flex;align-items:center;justify-content:end;gap:10px;margin-top:16px}.member-pagination span{margin-right:auto;color:var(--muted)}.member-details{display:grid;grid-template-columns:130px minmax(0,1fr);gap:14px;margin:0 0 24px}.member-details dt{color:var(--muted)}.member-details dd{margin:0;overflow-wrap:anywhere;white-space:pre-wrap}.member-description{white-space:pre-wrap;overflow-wrap:anywhere}@media(max-width:640px){.member-row.with-selection{grid-template-columns:18px 44px minmax(0,1fr)}.member-row.with-selection .member-actions{grid-column:3}.member-row{display:grid;grid-template-columns:44px minmax(0,1fr);gap:12px;padding:16px}.member-actions{grid-column:2}.member-actions button{padding:8px}.member-search{width:100%}.member-details{grid-template-columns:1fr;gap:8px}.member-details dd{margin-bottom:10px}.members-toolbar{gap:12px}}
</style>
