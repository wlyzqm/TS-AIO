<script setup lang="ts">
import {computed,onUnmounted,ref,watch} from 'vue'
import {api,type Command} from './api'
import {permissionNames} from './permissionNames'
type Choice={value:string,label:string,parent?:string,id?:string,description?:string,editable?:string}
type Permission={permsid?:string,permid?:string,permvalue:string,permskip?:string,permnegated?:string}
const props=defineProps<{server:string,commands:Command[],revision:number}>()
const emit=defineEmits<{command:[name:string,preset:Record<string,string>],unauthorized:[message:string]}>()
const kinds=[{id:'servergroup',label:'服务器组',field:'sgid',options:'servergroups'},{id:'channelgroup',label:'频道组',field:'cgid',options:'channelgroups'},{id:'channel',label:'频道',field:'cid',options:'channels'},{id:'client',label:'用户',field:'cldbid',options:'identities'},{id:'channelclient',label:'频道内的用户',field:'cid',options:'channels'}]
const available=computed(()=>kinds.filter(k=>has(k.id+'permlist')))
const kind=ref('servergroup'),target=ref(''),identity=ref(''),choices=ref<Choice[]>([]),identities=ref<Choice[]>([]),definitions=ref<Choice[]>([]),assigned=ref<Permission[]>([])
const members=ref<Record<string,string>[]|null>(null),memberNames=ref<Record<string,string>>({}),channelNames=ref<Record<string,string>>({}),memberBusy=ref(false)
const moreIdentities=ref(false),identityPageBusy=ref(false)
const loading=ref(false),reading=ref(false),saving=ref(false),error=ref(''),notice=ref(''),search=ref(''),showAll=ref(false),editing=ref(''),removePrompt=ref(false)
const draft=ref({value:'0',skip:false,negate:false})
const config=computed(()=>kinds.find(k=>k.id===kind.value)!)
const params=computed<Record<string,string>>(()=>({...{[config.value.field]:target.value},...(kind.value==='channelclient'?{cldbid:identity.value}:{})}))
const ready=computed(()=>!!target.value&&(kind.value!=='channelclient'||!!identity.value))
const context=computed(()=>JSON.stringify([props.server,kind.value,params.value]))
const canEdit=computed(()=>has(kind.value+'addperm'))
const group=computed(()=>['servergroup','channelgroup'].includes(kind.value))
let controller:AbortController|undefined,listController:AbortController|undefined,identityController:AbortController|undefined
function has(name:string){return props.commands.some(c=>c.name===name)}
function fail(e:any){if(e.name==='AbortError')return;if(e.status===401)emit('unauthorized',e.message);error.value=e.message}
function nameOf(p:Permission){return p.permsid||definitions.value.find(d=>d.id===p.permid)?.value||''}
const assignedByName=computed(()=>new Map(assigned.value.map(p=>[nameOf(p),p])))
function label(d:Choice){return permissionNames[d.value]||d.label||d.value}
function targetLabel(o:Choice){const path=[o.label],seen=new Set([o.value]);let parent=o.parent;while(parent&&parent!=='0'&&!seen.has(parent)){seen.add(parent);const p=choices.value.find(v=>v.value===parent);if(!p)break;path.unshift(p.label);parent=p.parent}return path.join(' / ')}
const rows=computed(()=>{const all=[...definitions.value];for(const p of assigned.value){const name=nameOf(p);if(name&&!all.some(d=>d.value===name))all.push({value:name,label:permissionNames[name]||name})}const q=search.value.toLowerCase().trim();return all.filter(d=>((showAll.value&&(!canEdit.value||d.editable==='true'))||assignedByName.value.has(d.value))&&(!q||[label(d),d.value,d.description].join(' ').toLowerCase().includes(q)))})
const visibleRows=computed(()=>rows.value.slice(0,limit.value)),limit=ref(80)
watch([search,showAll,kind,target,identity],()=>{limit.value=80;editing.value='';removePrompt.value=false})
async function load(){
 controller?.abort();listController?.abort();identityController?.abort();controller=new AbortController();const signal=controller.signal
 loading.value=true;reading.value=false;error.value='';notice.value='';members.value=null;assigned.value=[];editing.value='';definitions.value=[];choices.value=[]
 if(!available.value.some(k=>k.id===kind.value))kind.value=available.value[0]?.id||'channel'
 if(!available.value.length){loading.value=false;return}
 try{const [defs,opts]=await Promise.all([api<Choice[]>(`/servers/${props.server}/options/permissions`,'GET',undefined,signal),api<Choice[]>(`/servers/${props.server}/options/${config.value.options}`,'GET',undefined,signal)]);if(signal.aborted)return;definitions.value=defs;choices.value=opts;moreIdentities.value=config.value.options==='identities'&&opts.length===200;if(!opts.some(o=>o.value===target.value))target.value=opts[0]?.value||'';loading.value=false;await loadIdentities();await read()}catch(e){if(!signal.aborted)fail(e)}finally{if(!signal.aborted)loading.value=false}
}
async function loadIdentities(){
 identityController?.abort();const previous=identity.value;identities.value=[];identity.value='';if(kind.value!=='channelclient'||!target.value)return
 identityController=new AbortController();const signal=identityController.signal
 try{const data=await api<Choice[]>(`/servers/${props.server}/options/identities?cid=${encodeURIComponent(target.value)}`,'GET',undefined,signal);if(signal.aborted)return;identities.value=data;moreIdentities.value=data.length===200&&has('clientpermlist');identity.value=data.some(d=>d.value===previous)?previous:data[0]?.value||''}catch(e){if(!signal.aborted)fail(e)}
}
async function loadMoreIdentities(){
 const at=context.value,items=kind.value==='client'?choices:identities;identityPageBusy.value=true
 try{const data=await api<Choice[]>(`/servers/${props.server}/options/identities?start=${items.value.length}&cid=${encodeURIComponent(target.value)}`);if(at!==context.value)return;items.value.push(...data.filter(d=>!items.value.some(o=>o.value===d.value)));moreIdentities.value=data.length===200}catch(e){if(at===context.value)fail(e)}finally{identityPageBusy.value=false}
}
async function read(){
 listController?.abort();listController=new AbortController();const signal=listController.signal
 assigned.value=[];editing.value='';reading.value=false;if(!ready.value||loading.value)return;reading.value=true;error.value=''
 try{const data=await api<{rows:Permission[]}>(`/servers/${props.server}/commands/${kind.value}permlist`,'POST',{params:params.value},signal);if(!signal.aborted)assigned.value=data.rows}catch(e){if(!signal.aborted)fail(e)}finally{if(!signal.aborted)reading.value=false}
}
watch(()=>[props.server,props.revision,kind.value],load,{immediate:true})
watch(target,async()=>{members.value=null;if(loading.value)return;await loadIdentities();await read()})
watch(identity,()=>{if(!loading.value)read()})
function edit(d:Choice){const p=assignedByName.value.get(d.value);editing.value=d.value;removePrompt.value=false;draft.value={value:p?.permvalue||'0',skip:p?.permskip==='1',negate:p?.permnegated==='1'}}
async function save(remove=false){
 const at=context.value,name=editing.value,body={...params.value,permsid:name} as Record<string,string>
 if(!remove){body.permvalue=draft.value.value;if(['servergroup','client'].includes(kind.value))body.permskip=draft.value.skip?'1':'0';if(kind.value==='servergroup')body.permnegated=draft.value.negate?'1':'0'}
 saving.value=true;error.value='';notice.value=''
 try{await api(`/servers/${props.server}/commands/${kind.value}${remove?'delperm':'addperm'}`,'POST',{params:body});if(context.value===at){notice.value=remove?'已移除此处的显式权限；其他层级仍可能授予该权限。':'权限已保存';await read()}}catch(e){if(context.value===at)fail(e)}finally{saving.value=false}
}
async function viewMembers(){
 const at=context.value;memberBusy.value=true;error.value=''
 try{const [result,users,channels]=await Promise.all([api<{rows:Record<string,string>[]}>(`/servers/${props.server}/commands/${kind.value}clientlist`,'POST',{params:params.value}),api<Choice[]>(`/servers/${props.server}/options/identities`),kind.value==='channelgroup'?api<Choice[]>(`/servers/${props.server}/options/channels`):Promise.resolve([])]);if(at!==context.value)return;memberNames.value=Object.fromEntries(users.map(u=>[u.value,u.label]));channelNames.value=Object.fromEntries(channels.map(c=>[c.value,c.label]));members.value=result.rows}catch(e){if(at===context.value)fail(e)}finally{memberBusy.value=false}
}
function action(suffix:string){emit('command',kind.value+suffix,{...params.value,...(suffix==='rename'?{name:choices.value.find(o=>o.value===target.value)?.label||''}:{}),...(suffix==='copy'?{[kind.value==='servergroup'?'ssgid':'scgid']:target.value,name:(choices.value.find(o=>o.value===target.value)?.label||'')+' 副本'}:{})})}
onUnmounted(()=>{controller?.abort();listController?.abort();identityController?.abort()})
</script>
<template>
 <section class="permissions-workspace" aria-label="TeamSpeak 权限编辑器">
  <div class="tabs" aria-label="权限作用对象"><button v-for="k in available" :key="k.id" :class="{active:kind===k.id}" :aria-pressed="kind===k.id" :disabled="saving" @click="kind=k.id">{{k.label}}</button></div>
  <p v-if="!available.length" class="empty-inline">此账号没有权限查看授权对象。</p>
  <template v-else>
   <div class="permission-target"><label>{{config.label}}<select v-model="target" :disabled="loading||saving" aria-label="权限对象"><option v-if="!choices.length" value="">{{loading?'正在读取…':'暂无可选对象'}}</option><option v-for="o in choices" :key="o.value" :value="o.value">{{targetLabel(o)}}</option></select></label><label v-if="kind==='channelclient'">用户身份<select v-model="identity" :disabled="loading||saving" aria-label="频道内的用户"><option v-if="!identities.length" value="">暂无可选用户</option><option v-for="o in identities" :key="o.value" :value="o.value">{{o.label}}</option></select></label><button :disabled="loading||saving" @click="load">刷新</button></div>
   <button v-if="['client','channelclient'].includes(kind)&&moreIdentities" class="secondary" :disabled="identityPageBusy||saving" @click="loadMoreIdentities">{{identityPageBusy?'正在读取…':'加载更多用户身份'}}</button>
   <div v-if="group" class="permission-group-actions"><button v-if="has(kind+'add')" @click="action('add')">新建组</button><button v-if="target&&has(kind+'rename')" @click="action('rename')">重命名</button><button v-if="target&&has(kind+'copy')" @click="action('copy')">复制组</button><button v-if="target&&has(kind+'del')" class="danger-text" @click="action('del')">删除组</button><button v-if="target&&has(kind+'clientlist')" :disabled="memberBusy" @click="viewMembers">{{memberBusy?'正在读取…':'查看成员'}}</button><button v-if="kind==='servergroup'&&target&&has('servergroupaddclient')" @click="action('addclient')">添加成员</button><button v-if="kind==='servergroup'&&target&&has('servergroupdelclient')" @click="action('delclient')">移除成员</button></div>
   <button v-if="kind==='channelclient'&&ready&&has('setclientchannelgroup')" class="secondary" @click="emit('command','setclientchannelgroup',params)">设置此用户的频道组</button>
   <div v-if="members!==null" class="permission-members"><div class="section-intro"><strong>组成员 · {{members.length}}</strong><button @click="members=null">收起</button></div><p v-if="!members.length" class="empty-inline">此组没有成员。</p><ul v-else><li v-for="m in members.slice(0,limit)" :key="m.cldbid+':'+m.cid"><strong>{{m.client_nickname||memberNames[m.cldbid]||'未找到昵称的身份'}}</strong><span v-if="m.cid">{{channelNames[m.cid]||'未找到名称的频道'}}</span><button v-if="kind==='servergroup'&&has('servergroupdelclient')" @click="emit('command','servergroupdelclient',{sgid:target,cldbid:m.cldbid})">移出此组</button></li></ul><button v-if="members.length>limit" @click="limit+=80">显示更多成员</button></div>
   <p class="muted">这里只显示当前对象的显式设置。未设置不等于禁止，最终权限还会受到其他组和频道设置影响。</p>
   <p v-if="error" class="error" role="alert">{{error}}</p><p v-if="notice" class="notice" role="status">{{notice}}</p>
   <div class="permission-filter"><label class="permission-search">搜索权限<input v-model="search" type="search" placeholder="例如：发言、移动用户、修改频道" aria-label="搜索权限"></label><label class="check-label"><input v-model="showAll" type="checkbox">显示未设置的权限</label><span>{{rows.length}} 项</span></div>
   <p v-if="loading||reading" role="status">正在读取权限…</p>
   <div v-else-if="!rows.length" class="empty-inline">{{ready?'没有符合条件的权限；可开启“显示未设置的权限”后添加。':'请选择权限对象。'}}</div>
   <div v-else class="permission-list">
    <article v-for="d in visibleRows" :key="d.value" class="permission-row">
     <div class="permission-heading"><div><strong>{{label(d)}}</strong><small>{{d.value}}</small></div><small v-if="canEdit&&d.editable!=='true'">需服务器授权</small><span class="permission-value">{{!assignedByName.has(d.value)?'未设置':d.value.startsWith('b_')?(assignedByName.get(d.value)?.permvalue==='1'?'允许':'不允许'):assignedByName.get(d.value)?.permvalue}}</span><button v-if="canEdit&&ready&&d.editable==='true'" :disabled="saving" :aria-label="'编辑'+label(d)" @click="edit(d)">编辑</button></div>
     <form v-if="editing===d.value" class="permission-editor" @submit.prevent="save()">
      <label>权限值<select v-if="d.value.startsWith('b_')" v-model="draft.value" :disabled="saving"><option value="0">不允许</option><option value="1">允许</option></select><input v-else v-model="draft.value" type="number" step="1" min="-2147483648" max="2147483647" required :disabled="saving"></label>
      <details v-if="['servergroup','client'].includes(kind)"><summary>高级合并选项</summary><label class="check-label"><input v-model="draft.skip" type="checkbox" :disabled="saving">跳过频道权限覆盖（Skip）</label><label v-if="kind==='servergroup'" class="check-label"><input v-model="draft.negate" type="checkbox" :disabled="saving">使用较低的组权限值（Negate）</label></details>
      <div class="permission-editor-actions"><button type="submit" class="primary" :disabled="saving">{{saving?'正在保存…':'保存权限'}}</button><button type="button" :disabled="saving" @click="editing=''">取消</button><button v-if="assignedByName.has(d.value)&&has(kind+'delperm')" type="button" class="danger-text" :disabled="saving" @click="removePrompt=true">移除此处设置</button></div>
      <div v-if="removePrompt" class="permission-remove"><p>移除「{{label(d)}}」的显式设置后，将按其他层级决定权限。</p><button type="button" class="danger-text" :disabled="saving" @click="save(true)">确认移除</button></div>
     </form>
    </article>
   </div>
   <button v-if="rows.length>limit" class="secondary" @click="limit+=80">显示更多权限</button>
  </template>
 </section>
</template>
<style scoped>
.permission-members{border:1px solid var(--line);border-radius:12px;padding:0 16px;margin:16px 0}.permission-members ul{list-style:none;padding:0;max-height:360px;overflow:auto}.permission-members li{display:flex;gap:12px;align-items:center;padding:12px 0;border-top:1px solid var(--line)}.permission-members li strong{flex:1;min-width:0;overflow-wrap:anywhere}.permission-members li>span{overflow-wrap:anywhere;min-width:0}.permission-members li>button{flex-shrink:0}.permissions-workspace{max-width:1500px}.permission-target,.permission-group-actions,.permission-filter,.permission-editor-actions{display:flex;align-items:end;gap:12px;flex-wrap:wrap;margin:20px 0}.permission-target label{flex:1;min-width:220px;max-width:600px}.permission-target select{width:100%}.permission-group-actions{align-items:center;margin:12px 0}.permission-group-actions button{min-height:44px}.permission-search{flex:1;min-width:240px}.permission-filter input[type=search]{width:100%}.permission-filter>span{color:var(--muted);padding:12px 0}.permission-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.permission-row+.permission-row{border-top:1px solid var(--line)}.permission-heading{display:flex;align-items:center;gap:16px;padding:16px 20px}.permission-heading>div{flex:1;min-width:0}.permission-heading strong{font-size:17px}.permission-heading small{display:block;color:var(--muted);font-size:13px;overflow-wrap:anywhere;margin-top:5px}.permission-heading button{min-height:44px}.permission-value{min-width:72px;text-align:right;color:var(--accent)}.permission-editor{padding:0 20px 20px;background:var(--hover)}.permission-editor>label{display:block;max-width:320px}.permission-editor input[type=number],.permission-editor select{width:100%}.permission-editor details{margin-top:16px}.permission-editor summary{cursor:pointer;min-height:44px;display:flex;align-items:center}.permission-remove{border-top:1px solid var(--line);padding-top:12px}.permission-filter .check-label{padding-bottom:12px}@media(max-width:640px){.permission-members li{flex-wrap:wrap}.permission-heading{padding:12px;gap:8px}.permission-heading strong{font-size:16px}.permission-value{min-width:45px}.permission-target label{min-width:100%}.permission-editor{padding:0 12px 16px}.permission-filter{gap:4px}.permission-search{min-width:100%}}
</style>
