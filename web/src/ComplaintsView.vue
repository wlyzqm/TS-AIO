<script setup lang="ts">
import {computed,nextTick,onUnmounted,ref,watch} from 'vue'
import {api,type Command} from './api'
type Complaint={tcldbid:string,tname:string,fcldbid:string,fname:string,message:string,timestamp:string}
const props=defineProps<{server:string,rows:Record<string,any>[],commands:Command[],loading:boolean}>()
const emit=defineEmits<{refresh:[],unauthorized:[message:string]}>()
const search=ref(''),limit=ref(50),dialog=ref<HTMLDialogElement|null>(null),mode=ref(''),target=ref(''),reason=ref(''),selected=ref<Complaint|null>(null),targets=ref<{value:string,label:string}[]>([]),loadingTargets=ref(false),saving=ref(false),error=ref(''),notice=ref('')
let request:AbortController|undefined
const has=(name:string)=>props.commands.some(c=>c.name===name)
const matches=computed(()=>props.rows.filter(row=>[row.tname,row.fname,row.message].some(v=>String(v||'').toLocaleLowerCase().includes(search.value.toLocaleLowerCase()))))
const title=computed(()=>mode.value==='add'?'添加投诉':mode.value==='all'?'清除该用户的全部投诉':'撤销这条投诉')
function fail(e:any){if(e.status===401)emit('unauthorized',e.message);error.value=e.message||'操作失败'}
function time(value:string){return Number(value)>0?new Date(Number(value)*1000).toLocaleString():'时间未知'}
async function open(kind:string,row?:Complaint){
 mode.value=kind;selected.value=row?{...row}:null;error.value='';notice.value='';target.value='';reason.value='';targets.value=[]
 await nextTick();dialog.value?.showModal()
 if(kind!=='add')return
 request?.abort();const current=new AbortController();request=current;loadingTargets.value=true
 try{const data=await api<{value:string,label:string}[]>(`/servers/${props.server}/options/complaint-targets`,'GET',undefined,current.signal);if(!current.signal.aborted)targets.value=data}catch(e){if(!current.signal.aborted)fail(e)}finally{if(!current.signal.aborted)loadingTargets.value=false}
}
function close(){if(!saving.value)dialog.value?.close()}
function closed(){request?.abort();mode.value='';selected.value=null;targets.value=[];error.value='';loadingTargets.value=false}
async function save(){
 const name=mode.value==='add'?'complainadd':mode.value==='all'?'complaindelall':'complaindel'
 if(!has(name))return
 const params=mode.value==='add'?{tcldbid:target.value,message:reason.value}:mode.value==='all'?{tcldbid:selected.value!.tcldbid}:{tcldbid:selected.value!.tcldbid,fcldbid:selected.value!.fcldbid}
 saving.value=true;error.value=''
 try{await api(`/servers/${props.server}/commands/${name}`,'POST',{params});notice.value=title.value+' · 已完成';dialog.value?.close();emit('refresh')}catch(e){fail(e)}finally{saving.value=false}
}
watch(search,()=>limit.value=50)
onUnmounted(()=>request?.abort())
</script>

<template>
 <section class="complaints-view" aria-label="投诉管理">
  <div class="complaints-toolbar"><label>查找投诉<input v-model="search" type="search" placeholder="用户昵称或投诉原因"></label><button v-if="has('complainadd')" class="primary" @click="open('add')">添加投诉</button></div>
  <p v-if="notice" role="status">{{notice}}</p>
  <p v-if="!loading&&!matches.length" class="empty-inline">{{search?'没有匹配的投诉，请调整昵称或关键词。':'当前没有投诉。'}}</p>
  <div class="complaint-list"><article v-for="row in matches.slice(0,limit)" :key="row.tcldbid+':'+row.fcldbid" class="complaint-row">
   <div class="complaint-body"><h3>{{row.tname||'已删除的用户'}} <span>被投诉</span></h3><p>{{row.message||'未填写原因'}}</p><small>投诉人：{{row.fname||'已删除的用户'}} · {{time(row.timestamp)}}</small></div>
   <div class="complaint-actions"><button v-if="has('complaindel')" @click="open('one',row as Complaint)">撤销这条</button><button v-if="has('complaindelall')" class="danger-text" @click="open('all',row as Complaint)">清除该用户全部投诉</button></div>
  </article></div>
  <button v-if="matches.length>limit" @click="limit+=50">显示更多（还有 {{matches.length-limit}} 条）</button>
  <dialog ref="dialog" aria-labelledby="complaint-title" @close="closed" @cancel="saving&&$event.preventDefault()"><form @submit.prevent="save"><header class="dialog-heading"><h2 id="complaint-title">{{title}}</h2><button type="button" aria-label="关闭投诉对话框" :disabled="saving" @click="close">×</button></header><div class="dialog-body">
   <template v-if="mode==='add'"><p class="form-hint">以服务器 Query 身份提交。投诉可能触发 TeamSpeak 已配置的自动封禁规则。</p><label>被投诉的在线用户<select v-model="target" required :disabled="loadingTargets||saving"><option value="">{{loadingTargets?'正在读取在线成员…':'请选择用户'}}</option><option v-for="item in targets" :key="item.value" :value="item.value">{{item.label}}</option></select></label><p v-if="!loadingTargets&&!targets.length&&!error" class="form-hint">当前没有可投诉的在线成员。</p><label>投诉原因<textarea v-model="reason" required rows="4" :disabled="saving"></textarea></label></template>
   <template v-else><p v-if="mode==='all'">清除对「{{selected?.tname||'已删除的用户'}}」的全部投诉。此操作会删除其他投诉人提交的记录，无法撤销。</p><template v-else><p>撤销「{{selected?.fname||'已删除的用户'}}」对「{{selected?.tname||'已删除的用户'}}」的这条投诉？</p><blockquote>{{selected?.message}}</blockquote></template></template>
   <p v-if="error" class="error" role="alert">{{error}}</p>
  </div><footer class="dialog-footer"><button type="button" :disabled="saving" @click="close">取消</button><button class="primary" :disabled="saving||loadingTargets||(mode==='add'&&(!target||!reason.trim()))">{{saving?'正在执行…':mode==='add'?'提交投诉':'确认撤销'}}</button></footer></form></dialog>
 </section>
</template>

<style scoped>
.complaints-toolbar{display:flex;align-items:end;justify-content:space-between;gap:20px;margin-bottom:20px}.complaints-toolbar label{width:360px;max-width:100%}.complaint-row{display:flex;align-items:center;gap:24px;padding:20px;border-bottom:1px solid var(--line)}.complaint-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.complaint-list:empty{display:none}.complaint-row:last-child{border:0}.complaint-body{min-width:0;flex:1}.complaint-body h3{font-size:18px;overflow-wrap:anywhere}.complaint-body h3 span{font-size:14px;font-weight:400;color:var(--muted);margin-left:8px}.complaint-body p,blockquote{white-space:pre-wrap;overflow-wrap:anywhere}.complaint-body p{margin-bottom:8px}.complaint-body small{font-size:14px;color:var(--muted)}.complaint-actions{display:flex;flex-wrap:wrap;gap:8px}.complaint-actions button{min-height:44px}blockquote{margin:12px 0;padding:12px 16px;border-left:3px solid var(--accent);background:var(--hover)}@media(max-width:700px){.complaints-toolbar{align-items:stretch;flex-direction:column;gap:12px}.complaints-toolbar label{width:100%}.complaints-toolbar>.primary{align-self:start}.complaint-row{align-items:start;flex-direction:column;padding:16px;gap:12px}.complaint-actions{width:100%}.complaint-actions button{padding:8px}}
</style>
