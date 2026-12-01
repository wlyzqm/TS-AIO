<script setup lang="ts">
import {computed,nextTick,onUnmounted,ref,watch} from 'vue'
import {api,type Command} from './api'
type Ban=Record<string,string>
const props=defineProps<{server:string,rows:Record<string,any>[],commands:Command[],loading:boolean}>()
const emit=defineEmits<{refresh:[],unauthorized:[message:string]}>()
const records=ref<Ban[]>([]),page=ref(0),pageBusy=ref(false),search=ref(''),notice=ref(''),error=ref(''),dialog=ref<HTMLDialogElement|null>(null),mode=ref(''),selected=ref<Ban|null>(null),saving=ref(false),formError=ref('')
const targets=ref<{value:string,label:string,uid:string}[]>([]),targetsBusy=ref(false),target=ref(''),ruleType=ref('uid'),pattern=ref(''),regex=ref(false),reason=ref(''),duration=ref(1),unit=ref(3600),permanent=ref(false),acknowledged=ref(false)
let request:AbortController|undefined,targetRequest:AbortController|undefined
const has=(name:string)=>props.commands.some(c=>c.name===name)
const matches=computed(()=>records.value.filter(row=>[row.lastnickname,row.ip,row.name,row.uid,row.mytsid,row.reason].some(v=>String(v||'').toLocaleLowerCase().includes(search.value.toLocaleLowerCase()))))
const title=computed(()=>({client:'封禁在线成员',rule:'添加封禁规则',one:'解除这条封禁',all:'解除全部封禁'}[mode.value]||'封禁管理'))
function label(row:Ban){return row.lastnickname||row.name||row.ip||(row.uid?'用户身份':'myTeamSpeak 身份')}
function date(value:number){return value>0?new Date(value*1000).toLocaleString():'—'}
function created(row:Ban){const value=Number(row.created);return value>1e12?value/1000:value}
function fail(e:any){if(e.status===401)emit('unauthorized',e.message);return e.message||'操作失败'}
async function turn(delta:number){
 request?.abort();const current=new AbortController();request=current;pageBusy.value=true;error.value='';const next=page.value+delta
 try{const data=await api<{rows:Ban[]}>(`/servers/${props.server}/commands/banlist`,'POST',{params:{start:String(next*100),duration:'100'}},current.signal);if(current.signal.aborted)return;records.value=data.rows;page.value=next;search.value=''}catch(e){if(!current.signal.aborted)error.value=fail(e)}finally{if(!current.signal.aborted)pageBusy.value=false}
}
async function open(kind:string,row?:Ban){
 mode.value=kind;selected.value=row?{...row}:null;formError.value='';notice.value='';target.value='';pattern.value='';regex.value=false;ruleType.value='uid';reason.value='';duration.value=1;unit.value=3600;permanent.value=false;acknowledged.value=false;targets.value=[]
 await nextTick();dialog.value?.showModal()
 if(kind!=='client')return
 targetRequest?.abort();const current=new AbortController();targetRequest=current;targetsBusy.value=true
 try{const data=await api<{value:string,label:string,uid:string}[]>(`/servers/${props.server}/options/ban-targets`,'GET',undefined,current.signal);if(!current.signal.aborted)targets.value=data}catch(e){if(!current.signal.aborted)formError.value=fail(e)}finally{if(!current.signal.aborted)targetsBusy.value=false}
}
function close(){if(!saving.value)dialog.value?.close()}
function closed(){targetRequest?.abort();mode.value='';selected.value=null;targets.value=[];formError.value='';targetsBusy.value=false}
async function save(){
 let name='',params:Record<string,string>={}
 if(mode.value==='one'){name='bandel';params.banid=selected.value!.banid}
 else if(mode.value==='all'){if(!acknowledged.value)return;name='bandelall'}
 else{const seconds=permanent.value?0:duration.value*unit.value;if(!Number.isInteger(seconds)||seconds<0||(!permanent.value&&seconds<1)||seconds>2147483647){formError.value='请输入有效的正整数时长';return};params={time:String(seconds),banreason:reason.value};if(mode.value==='client'){if(!acknowledged.value)return;name='banclient';params.clid=target.value;params.expected_uid=targets.value.find(t=>t.value===target.value)?.uid||''}else{name='banadd';params[ruleType.value]=['ip','name'].includes(ruleType.value)&&!regex.value?'^'+pattern.value.replace(/[.*+?^${}()|[\]\\]/g,'\\$&')+'$':pattern.value}}
 if(!has(name))return
 saving.value=true;formError.value=''
 try{await api(`/servers/${props.server}/commands/${name}`,'POST',{params});notice.value=title.value+' · 已完成';dialog.value?.close();emit('refresh')}catch(e){formError.value=fail(e)}finally{saving.value=false}
}
watch(()=>props.rows,rows=>{request?.abort();pageBusy.value=false;records.value=rows;page.value=0;search.value=''}, {immediate:true})
onUnmounted(()=>{request?.abort();targetRequest?.abort()})
</script>

<template>
 <section class="bans-view" aria-label="封禁管理"><div class="bans-toolbar"><label>筛选本页<input v-model="search" type="search" placeholder="昵称、地址或封禁原因"></label><div><button v-if="has('banclient')" class="primary" @click="open('client')">封禁在线成员</button><button v-if="has('banadd')" @click="open('rule')">添加规则</button><button v-if="has('bandelall')" class="danger-text" @click="open('all')">解除全部封禁</button></div></div>
  <p class="muted">在线成员封禁可能包含多条规则。解除其中一条不会自动解除其余规则。</p><p v-if="notice" role="status">{{notice}}</p><p v-if="error" class="error" role="alert">{{error}}</p>
  <div class="ban-list"><article v-for="row in matches" :key="row.banid" class="ban-row"><div class="ban-body"><h3>{{label(row)}}</h3><p>{{row.reason||'未填写封禁原因'}}</p><dl><template v-for="(label,key) in {ip:'IP 规则',name:'昵称规则',uid:'身份',mytsid:'myTeamSpeak'}" :key="key"><template v-if="row[key]"><dt>{{label}}</dt><dd>{{row[key]}}</dd></template></template><dt>有效至</dt><dd>{{Number(row.duration)===0?'永久':date(created(row)+Number(row.duration))}}</dd><dt>操作者</dt><dd>{{row.invokername||'未知'}} · {{date(created(row))}}</dd></dl></div><button v-if="has('bandel')" @click="open('one',row)">解除这条</button></article></div>
  <p v-if="!props.loading&&!pageBusy&&!matches.length" class="empty-inline">{{search?'本页没有匹配的封禁，请调整关键词或翻页。':'当前页没有封禁记录。'}}</p><footer class="ban-pages"><span>第 {{page+1}} 页 · {{matches.length}} 条</span><button :disabled="props.loading||pageBusy||page===0" @click="turn(-1)">上一页</button><button :disabled="props.loading||pageBusy||records.length<100" @click="turn(1)">下一页</button></footer>
  <dialog :class="{'adaptive-dialog':mode!=='delete'}" ref="dialog" aria-labelledby="ban-title" @close="closed" @cancel="saving&&$event.preventDefault()"><form @submit.prevent="save"><header class="dialog-heading"><h2 id="ban-title">{{title}}</h2><button type="button" aria-label="关闭封禁对话框" :disabled="saving" @click="close">×</button></header><div class="dialog-body">
   <template v-if="mode==='one'"><p>解除「{{selected&&label(selected)}}」的这条封禁？</p><p class="form-hint">{{selected?.reason||'未填写原因'}}。同一用户的其他封禁规则会保留。</p></template>
   <template v-else-if="mode==='all'"><p>解除这台服务器的全部封禁，包括当前页之外的记录。此前被封禁的用户将可以重新连接。</p><label class="check-label"><input v-model="acknowledged" type="checkbox" :disabled="saving">我确认解除整个服务器的全部封禁，此操作无法撤销。</label></template>
   <template v-else><template v-if="mode==='client'"><label>在线成员<select v-model="target" required :disabled="targetsBusy||saving"><option value="">{{targetsBusy?'正在读取成员…':'请选择用户'}}</option><option v-for="t in targets" :key="t.value" :value="t.value">{{t.label}}</option></select></label><p class="form-hint">TeamSpeak 会封禁该成员的 IP、用户身份及可能关联的 myTeamSpeak 身份；共用该 IP 的其他用户也可能无法连接。</p><label class="check-label"><input v-model="acknowledged" type="checkbox" :disabled="saving">确认按上述范围封禁所选成员</label></template>
    <template v-else><label>封禁条件<select v-model="ruleType" :disabled="saving"><option value="uid">用户身份 UID</option><option value="ip">IP 地址</option><option value="name">用户昵称</option><option value="mytsid">myTeamSpeak 身份</option></select></label><label>匹配内容<input v-model="pattern" required :disabled="saving" autocomplete="off"></label><label v-if="['ip','name'].includes(ruleType)" class="check-label"><input v-model="regex" type="checkbox" :disabled="saving">使用正则表达式（默认精确匹配）</label></template>
    <label>封禁原因<textarea v-model="reason" rows="3" :disabled="saving"></textarea></label><label class="check-label"><input v-model="permanent" type="checkbox" :disabled="saving">永久封禁</label><div v-if="!permanent" class="ban-duration"><label>时长<input v-model.number="duration" type="number" min="1" step="1" required :disabled="saving"></label><label>单位<select v-model.number="unit" :disabled="saving"><option :value="60">分钟</option><option :value="3600">小时</option><option :value="86400">天</option></select></label></div>
   </template><p v-if="formError" class="error" role="alert">{{formError}}</p>
  </div><footer class="dialog-footer"><button type="button" :disabled="saving" @click="close">取消</button><button class="primary" :disabled="saving||targetsBusy||(['client','all'].includes(mode)&&!acknowledged)">{{saving?'正在执行…':mode==='client'||mode==='rule'?'确认封禁':'确认解除'}}</button></footer></form></dialog>
 </section>
</template>

<style scoped>
.bans-toolbar{display:flex;justify-content:space-between;align-items:end;gap:20px;flex-wrap:wrap;margin-bottom:20px}.bans-toolbar>label{width:340px;max-width:100%}.bans-toolbar>div{display:flex;gap:8px;flex-wrap:wrap}.ban-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.ban-list:empty{display:none}.ban-row{display:flex;gap:24px;align-items:center;padding:20px}.ban-row+.ban-row{border-top:1px solid var(--line)}.ban-body{min-width:0;flex:1}.ban-body h3{font-size:18px;overflow-wrap:anywhere}.ban-body p{margin-bottom:10px;white-space:pre-wrap;overflow-wrap:anywhere}.ban-body dl{display:grid;grid-template-columns:100px minmax(0,1fr);gap:7px;margin:0;font-size:14px}.ban-body dt{color:var(--muted)}.ban-body dd{margin:0;overflow-wrap:anywhere}.ban-row>button{min-height:44px}.ban-pages{display:flex;gap:8px;align-items:center;margin-top:16px}.ban-pages span{margin-right:auto;color:var(--muted)}.ban-duration{display:grid;grid-template-columns:1fr 1fr;gap:16px}.ban-duration label{min-width:0}@media(max-width:640px){.bans-toolbar>label{width:100%}.ban-row{align-items:stretch;flex-direction:column;gap:12px;padding:16px}.ban-row>button{align-self:start}.ban-body dl{grid-template-columns:75px minmax(0,1fr)}}
</style>
