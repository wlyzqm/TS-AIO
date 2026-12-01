<script setup lang="ts">
import {computed,nextTick,onUnmounted,ref,watch} from 'vue'
import {api,type Command} from './api'
type Choice={value:string,label:string,parent?:string,type?:string}
type Entry=Record<string,any>
const props=defineProps<{server:string,kind:'tokenlist'|'servertemppasswordlist',rows:Entry[],commands:Command[],loading:boolean}>()
const emit=defineEmits<{refresh:[],unauthorized:[message:string]}>()
const temporary=computed(()=>props.kind==='servertemppasswordlist'),noun=computed(()=>temporary.value?'临时密码':'特权密钥')
const search=ref(''),limit=ref(50),groups=ref<Choice[]>([]),channelGroups=ref<Choice[]>([]),channels=ref<Choice[]>([]),optionsBusy=ref(false),optionsError=ref(''),notice=ref(''),error=ref('')
const dialog=ref<HTMLDialogElement|null>(null),mode=ref(''),selected=ref<Entry|null>(null),saving=ref(false),showPassword=ref(false),revealed=ref('')
const groupType=ref('0'),group=ref(''),channel=ref('0'),description=ref(''),password=ref(''),channelPassword=ref(''),duration=ref(1),unit=ref(3600)
let request:AbortController|undefined
const has=(name:string)=>props.commands.some(c=>c.name===name)
const addCommand=computed(()=>temporary.value?'servertemppasswordadd':'tokenadd'),deleteCommand=computed(()=>temporary.value?'servertemppassworddel':'tokendelete')
const groupChoices=computed(()=>groupType.value==='0'?groups.value:channelGroups.value)
const filtered=computed(()=>props.rows.filter(row=>(String(row.desc||row.token_description||'')+' '+groupName(row)+' '+channelName(String(row.tcid??row.token_id2??'0'))).toLocaleLowerCase().includes(search.value.toLocaleLowerCase())))
function secret(row:Entry){return String(temporary.value?row.pw_clear:row.token)}
function channelName(id:string){if(id==='0')return temporary.value?'服务器默认频道':'整个服务器';const parts:string[]=[],seen=new Set<string>();let key=id;while(key&&key!=='0'&&!seen.has(key)){seen.add(key);const c=channels.value.find(c=>c.value===key);if(!c)break;parts.unshift(c.label);key=c.parent||''}return parts.join(' / ')||'频道名称不可用'}
function groupName(row:Entry){if(temporary.value)return '';return (String(row.token_type)==='0'?groups.value:channelGroups.value).find(g=>g.value===String(row.token_id1))?.label||'权限组名称不可用'}
function date(value:any){return Number(value)>0?new Date(Number(value)*1000).toLocaleString():'—'}
function fail(e:any){if(e.status===401)emit('unauthorized',e.message);return e.message||'操作失败'}
async function loadOptions(){
 request?.abort();const current=new AbortController();request=current;optionsBusy.value=true;optionsError.value=''
 try{const [c,s,g]=await Promise.all([api<Choice[]>(`/servers/${props.server}/options/channels`,'GET',undefined,current.signal),temporary.value?Promise.resolve([]):api<Choice[]>(`/servers/${props.server}/options/servergroups`,'GET',undefined,current.signal),temporary.value?Promise.resolve([]):api<Choice[]>(`/servers/${props.server}/options/channelgroups`,'GET',undefined,current.signal)]);if(current.signal.aborted)return;channels.value=c;groups.value=s;channelGroups.value=g}catch(e){if(!current.signal.aborted)optionsError.value=fail(e)}finally{if(!current.signal.aborted)optionsBusy.value=false}
}
function generate(){password.value=Array.from(crypto.getRandomValues(new Uint8Array(16)),v=>v.toString(16).padStart(2,'0')).join('')}
async function open(kind:string,row?:Entry){mode.value=kind;selected.value=row?{...row}:null;error.value='';notice.value='';revealed.value='';showPassword.value=false;description.value='';groupType.value='0';group.value='';channel.value='0';duration.value=1;unit.value=3600;channelPassword.value='';password.value='';if(kind==='add'&&temporary.value)generate();await nextTick();dialog.value?.showModal()}
function close(){if(!saving.value)dialog.value?.close()}
function closed(){mode.value='';selected.value=null;password.value='';channelPassword.value='';showPassword.value=false;error.value=''}
async function copy(row:Entry){
 const value=secret(row)
 try{await navigator.clipboard.writeText(value);notice.value=noun.value+'已复制'}catch{revealed.value=value;notice.value='浏览器不允许自动复制，已显示内容；请选中复制。';await nextTick();const field=[...document.querySelectorAll<HTMLInputElement>('.credential-secret input')].find(input=>input.value===value);field?.focus();field?.select()}
}
async function save(){
 let name='',params:Record<string,string>={}
 if(mode.value==='delete'){name=deleteCommand.value;params=temporary.value?{pw:secret(selected.value!)}:{token:secret(selected.value!)}}
 else if(temporary.value){const seconds=duration.value*unit.value;if(!Number.isInteger(seconds)||seconds<1||seconds>2147483647){error.value='请输入有效的正整数时长';return};name=addCommand.value;params={pw:password.value,desc:description.value,duration:String(seconds),tcid:channel.value,tcpw:channelPassword.value}}
 else{name=addCommand.value;params={tokentype:groupType.value,tokenid1:group.value,tokenid2:groupType.value==='0'?'0':channel.value,tokendescription:description.value}}
 if(!has(name))return
 saving.value=true;error.value=''
 try{await api(`/servers/${props.server}/commands/${name}`,'POST',{params});notice.value=noun.value+(mode.value==='delete'?'已撤销':'已创建，可在列表中复制');dialog.value?.close();emit('refresh')}catch(e){error.value=fail(e)}finally{saving.value=false}
}
watch(groupType,()=>{group.value='';channel.value=groupType.value==='0'?'0':''})
watch(search,()=>limit.value=50)
watch(()=>props.rows,()=>revealed.value='')
loadOptions()
onUnmounted(()=>request?.abort())
</script>

<template>
 <section class="credentials-view" :aria-label="noun+'管理'">
  <div class="credentials-toolbar"><label>查找{{noun}}<input v-model="search" type="search" placeholder="用途、权限组或频道"></label><button v-if="has(addCommand)" class="primary" :disabled="optionsBusy" @click="open('add')">创建{{noun}}</button></div>
  <p class="muted">{{temporary?'给访客一个有期限的服务器密码，可指定加入的频道。':'把指定权限组授予持有者，密钥在 TeamSpeak 中使用一次后失效。'}}</p>
  <p v-if="optionsError" class="error" role="alert">{{optionsError}} <button @click="loadOptions">重新读取名称</button></p><p v-if="notice" role="status">{{notice}}</p>
  <p v-if="!loading&&!filtered.length" class="empty-inline">{{search?'没有匹配记录，请调整关键词。':'当前没有'+noun+'。'}}</p>
  <div class="credential-list"><article v-for="row in filtered.slice(0,limit)" :key="secret(row)" class="credential-row">
   <div class="credential-main"><h3>{{row.desc||row.token_description||'未填写用途说明'}}</h3><p v-if="temporary">加入 {{channelName(String(row.tcid))}}<br>有效至 {{date(row.end)}}</p><p v-else>{{groupName(row)}} · {{channelName(String(row.token_id2))}}<br>创建于 {{date(row.token_created)}}</p>
    <label class="credential-secret"><span class="sr-only">{{noun}}内容</span><input readonly :type="revealed===secret(row)?'text':'password'" :value="secret(row)" autocomplete="off" @focus="($event.target as HTMLInputElement).select()"></label>
   </div><div class="credential-actions"><button @click="revealed=revealed===secret(row)?'':secret(row)">{{revealed===secret(row)?'隐藏':'显示'}}</button><button @click="copy(row)">复制</button><button v-if="has(deleteCommand)" class="danger-text" @click="open('delete',row)">撤销</button></div>
  </article></div><button v-if="filtered.length>limit" @click="limit+=50">显示更多（还有 {{filtered.length-limit}} 条）</button>
  <dialog :class="{'adaptive-dialog':mode!=='delete'}" ref="dialog" aria-labelledby="credential-title" @close="closed" @cancel="saving&&$event.preventDefault()"><form @submit.prevent="save"><header class="dialog-heading"><h2 id="credential-title">{{mode==='delete'?'撤销':'创建'}}{{noun}}</h2><button type="button" aria-label="关闭凭据对话框" :disabled="saving" @click="close">×</button></header><div class="dialog-body">
   <template v-if="mode==='delete'"><p>撤销「{{selected?.desc||selected?.token_description||'未填写用途说明'}}」的{{noun}}？</p><p class="form-hint">{{temporary?'撤销后不能再用它加入服务器，已经在线的用户不会被踢出。':'撤销后，这个密钥无法再用于获得权限组；已经授予的权限不会被撤回。'}}</p></template>
   <template v-else><label>用途说明<input v-model="description" placeholder="例如：周末活动访客" :disabled="saving"></label>
    <template v-if="temporary"><label>临时服务器密码<div class="credential-password"><input v-model="password" :type="showPassword?'text':'password'" required autocomplete="new-password" :disabled="saving"><button type="button" @click="showPassword=!showPassword">{{showPassword?'隐藏':'显示'}}</button></div></label><button type="button" :disabled="saving" @click="generate">重新生成随机密码</button><div class="credential-duration"><label>有效时长<input v-model.number="duration" type="number" min="1" step="1" required :disabled="saving"></label><label>单位<select v-model.number="unit" :disabled="saving"><option :value="60">分钟</option><option :value="3600">小时</option><option :value="86400">天</option></select></label></div></template>
    <template v-else><label>授予哪类权限<select v-model="groupType" :disabled="saving"><option value="0">服务器权限组</option><option value="1">频道权限组</option></select></label><label>权限组<select v-model="group" required :disabled="saving||optionsBusy"><option value="">请选择权限组</option><option v-for="g in groupChoices" :key="g.value" :value="g.value">{{g.label}}</option></select></label></template>
    <label v-if="temporary||groupType==='1'">{{temporary?'加入频道':'适用频道'}}<select v-model="channel" required :disabled="saving||optionsBusy"><option v-if="temporary" value="0">服务器默认频道</option><option v-else value="">请选择频道</option><option v-for="c in channels" :key="c.value" :value="c.value">{{channelName(c.value)}}</option></select></label><label v-if="temporary&&channel!=='0'">频道密码 <small>频道未设置密码时留空</small><input v-model="channelPassword" type="password" autocomplete="new-password" :disabled="saving"></label>
   </template><p v-if="error" class="error" role="alert">{{error}}</p>
  </div><footer class="dialog-footer"><button type="button" :disabled="saving" @click="close">取消</button><button class="primary" :disabled="saving||optionsBusy">{{saving?'正在执行…':mode==='delete'?'确认撤销':'创建'+noun}}</button></footer></form></dialog>
 </section>
</template>

<style scoped>
.credentials-toolbar{display:flex;align-items:end;justify-content:space-between;gap:20px;margin-bottom:20px}.credentials-toolbar label{width:360px;max-width:100%}.credential-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.credential-list:empty{display:none}.credential-row{display:flex;align-items:center;gap:24px;padding:20px}.credential-row+.credential-row{border-top:1px solid var(--line)}.credential-main{min-width:0;flex:1}.credential-main h3{font-size:18px;overflow-wrap:anywhere}.credential-main p{font-size:15px;color:var(--muted);margin-bottom:12px;overflow-wrap:anywhere}.credential-secret{max-width:620px}.credential-secret input{font-family:monospace}.credential-actions{display:flex;gap:8px;flex-wrap:wrap}.credential-actions button{min-height:44px}.credential-password{display:flex;align-items:center;gap:8px}.credential-password input{min-width:0;flex:1}.credential-password button{flex-shrink:0}.credential-duration{display:grid;grid-template-columns:1fr 1fr;gap:16px;margin-top:16px}.credential-duration label{min-width:0}@media(max-width:640px){.credentials-toolbar{align-items:stretch;flex-direction:column;gap:12px}.credentials-toolbar label{width:100%}.credentials-toolbar>.primary{align-self:start}.credential-row{align-items:stretch;flex-direction:column;padding:16px;gap:12px}.credential-duration{gap:12px}}
</style>
