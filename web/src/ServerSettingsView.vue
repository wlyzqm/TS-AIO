<script setup lang="ts">
import {computed,nextTick,onBeforeUnmount,onMounted,ref} from 'vue'
import {api,type Command,type CommandField} from './api'

const props=defineProps<{server:string; command:Command; inline?:boolean}>()
const emit=defineEmits<{refresh:[];unauthorized:[message:string]}>()
const dialog=ref<HTMLDialogElement>(), loading=ref(false), saving=ref(false), error=ref(''), section=ref('基础')
const notice=ref('')
const baseline=ref<Record<string,string>>({}), draft=ref<Record<string,string>>({})
const passwordMode=ref('keep'), options=ref<Record<string,{value:string;label:string}[]>>({})
const fields=computed(()=>props.command.fields||[])
const sections=computed(()=>[...new Set(fields.value.map(f=>f.section||'基础'))])
const changes=computed(()=>Object.fromEntries(fields.value.filter(f=>f.secret?passwordMode.value!=='keep':draft.value[f.name]!==undefined&&draft.value[f.name]!==baseline.value[f.name]).map(f=>[f.name,f.secret&&passwordMode.value==='clear'?'':draft.value[f.name]||''])))
const count=computed(()=>Object.keys(changes.value).length)
let controller:AbortController|undefined
function unavailable(f:CommandField){return !f.secret&&baseline.value[f.name]===undefined}
function report(e:any){error.value=e.message||'操作失败';if(e.status===401)emit('unauthorized',error.value)}
async function open(){
 error.value='';notice.value='';section.value='基础';baseline.value={};draft.value={};options.value={};passwordMode.value='keep';loading.value=true
 if(!props.inline)dialog.value?.showModal();controller?.abort();const request=new AbortController();controller=request
 try {
  const results=await Promise.allSettled([
   api(`/servers/${props.server}/commands/serverinfo`,'POST',{params:{}},request.signal),
   ...['servergroups','channelgroups'].map(kind=>api(`/servers/${props.server}/options/${kind}`,'GET',undefined,request.signal))
  ])
  if(request.signal.aborted||controller!==request)return
  const info=results[0];if(info.status==='rejected')throw info.reason
  const row=info.value.rows[0];if(!row)throw new Error('没有读取到服务器设置')
  // Password hashes from serverinfo are never echoed into the form or sent back.
  for(const f of fields.value)if(!f.secret&&row[f.name]!==undefined)baseline.value[f.name]=String(row[f.name])
  draft.value={...baseline.value}
  for(const [i,kind] of ['servergroups','channelgroups'].entries()){
   const result=results[i+1];if(result?.status==='fulfilled')options.value[kind]=result.value;else if(result?.status==='rejected')report(result.reason)
  }
 }catch(e:any){if(e.name!=='AbortError')report(e)}finally{if(controller===request)loading.value=false}
}
function close(){if(saving.value)return;if(count.value&&!window.confirm('放弃尚未保存的设置？'))return;if(props.inline){draft.value={...baseline.value};passwordMode.value='keep';return};controller?.abort();dialog.value?.close()}
async function save(){
 if(!count.value||loading.value||saving.value)return
 error.value=''
 for(const f of fields.value){
  if(!(f.name in changes.value))continue
  const raw=changes.value[f.name]||''
  if((f.input==='integer'&&!/^\d+$/.test(raw))||(f.secret&&passwordMode.value==='set'&&!raw)){
   section.value=f.section||'基础';error.value=f.label+'：请填写有效值';await nextTick();dialog.value?.querySelector<HTMLElement>(`[name="${f.name}"]`)?.focus();return
  }
 }
 saving.value=true
 try{await api(`/servers/${props.server}/commands/serveredit`,'POST',{params:changes.value});if(props.inline){await open();notice.value='服务器设置已保存。'}else{dialog.value?.close();emit('refresh')}}
 catch(e:any){report(e)}finally{saving.value=false}
}
defineExpose({reload:open})
onMounted(()=>{if(props.inline)open()})
onBeforeUnmount(()=>controller?.abort())
</script>

<template>
 <button v-if="!inline" class="primary" @click="open">服务器设置</button>
 <component :is="inline?'section':'dialog'" ref="dialog" :class="inline?'server-settings-inline':'server-settings-dialog'" :aria-labelledby="inline?undefined:'server-settings-title'" :aria-label="inline?'TeamSpeak 服务器设置':undefined" @cancel.prevent="close" @close="draft={};baseline={};passwordMode='keep'">
  <form @submit.prevent="save">
   <header v-if="!inline" class="dialog-heading"><div><p class="eyebrow">TEAMSPEAK</p><h2 id="server-settings-title">服务器设置</h2></div><button type="button" aria-label="关闭服务器设置" :disabled="saving" @click="close">×</button></header>
   <div class="settings-layout">
    <nav aria-label="设置分类"><button v-for="name in sections" :key="name" type="button" :aria-pressed="section===name" :class="{active:section===name}" @click="section=name">{{name}}<span v-if="fields.some(f=>f.section===name&&f.name in changes)" aria-label="有未保存的修改"> ·</span></button></nav>
    <div class="settings-content">
     <p v-if="loading" role="status">正在读取当前设置…</p>
     <template v-else><h3>{{section}}</h3><p class="form-hint">只保存你修改的项目。设置会直接应用到此 TeamSpeak 服务器。</p>
      <div class="settings-fields">
       <label v-for="f in fields.filter(f=>f.section===section)" :key="f.name" :class="{'wide-field':f.input==='textarea'||f.secret}">
        <span>{{f.label}}</span>
        <template v-if="f.secret"><select v-model="passwordMode" :disabled="saving" aria-label="服务器密码操作"><option value="keep">保留现有密码</option><option value="set">设置新密码</option><option value="clear">清除密码，允许免密连接</option></select><input v-if="passwordMode==='set'" v-model="draft[f.name]" type="password" autocomplete="new-password" :name="f.name" :disabled="saving" required placeholder="输入新的服务器连接密码"></template>
        <select v-else-if="f.input==='boolean'" v-model="draft[f.name]" :name="f.name" :disabled="saving||unavailable(f)"><option value="0">关闭</option><option value="1">启用</option></select>
        <select v-else-if="f.options" v-model="draft[f.name]" :name="f.name" :disabled="saving||unavailable(f)"><option v-for="o in f.options" :key="o[0]" :value="o[0]">{{o[1]}}</option></select>
        <select v-else-if="f.input==='servergroups'||f.input==='channelgroups'" v-model="draft[f.name]" :name="f.name" :disabled="saving||unavailable(f)||!options[f.input]"><option v-if="!options[f.input]?.some(o=>o.value===draft[f.name])" :value="draft[f.name]">当前组（名称不可用）</option><option v-for="o in options[f.input]||[]" :key="o.value" :value="o.value">{{o.label}}</option></select>
        <textarea v-else-if="f.input==='textarea'" v-model="draft[f.name]" :name="f.name" rows="3" :disabled="saving||unavailable(f)"></textarea>
        <input v-else v-model="draft[f.name]" :name="f.name" type="text" :inputmode="f.input==='integer'?'numeric':f.input==='decimal'?'decimal':'text'" :disabled="saving||unavailable(f)">
        <small v-if="unavailable(f)">当前服务器未返回此项，暂不能编辑。</small><small v-else-if="f.hint">{{f.hint}}</small>
       </label>
      </div>
     </template>
    </div>
   </div>
   <p v-if="notice" class="notice" role="status">{{notice}}</p>
   <p v-if="error" class="error settings-error" role="alert">{{error}}</p>
   <footer class="dialog-footer"><span aria-live="polite">{{count?`${count} 项未保存`:'尚无修改'}}</span><button type="button" class="secondary" :disabled="saving" @click="close">{{inline?'还原修改':'取消'}}</button><button class="primary" :disabled="saving||loading||!count">{{saving?'正在保存…':'保存更改'}}</button></footer>
  </form>
 </component>
</template>

<style scoped>
.server-settings-dialog{width:960px}
.server-settings-inline .settings-layout{grid-template-columns:1fr;min-height:0}.server-settings-inline .settings-layout nav{padding:0 0 12px;border-right:0;border-bottom:1px solid var(--line);flex-direction:row;flex-wrap:wrap;overflow:visible}.server-settings-inline .settings-layout nav button{width:auto;min-height:44px;font-size:13px;padding:8px 12px}.server-settings-inline .settings-content{padding:20px 0}.server-settings-inline .settings-content h3{font-size:17px}.server-settings-inline .settings-fields{grid-template-columns:minmax(0,1fr);gap:16px}.server-settings-inline .settings-fields label,.server-settings-inline .settings-fields input,.server-settings-inline .settings-fields select,.server-settings-inline .settings-fields textarea{font-size:14px}.server-settings-inline .dialog-footer{padding:18px 0 0}.server-settings-inline .settings-error{margin:12px 0}
.settings-layout{display:grid;grid-template-columns:180px minmax(0,1fr);min-height:400px;overflow-y:auto}
.settings-layout nav{padding:20px 12px;border-right:1px solid var(--line);display:flex;flex-direction:column;gap:6px}
.settings-layout nav button{text-align:left;min-height:44px;padding:10px 14px;font-size:16px;white-space:nowrap;border-radius:8px}
.settings-layout nav button.active{background:var(--surface-hover,var(--accent-soft));color:var(--text)}
.settings-content{padding:24px;min-width:0}.settings-content h3{font-size:21px;margin:0 0 8px}.settings-content>.form-hint{margin:0 0 22px}
.settings-fields{display:grid;grid-template-columns:repeat(2,minmax(0,1fr));gap:22px}.settings-fields label{font-size:16px;gap:9px;min-width:0}.settings-fields input,.settings-fields select,.settings-fields textarea{font-size:16px;width:100%;min-width:0}.settings-fields small{font-size:14px;line-height:1.5;color:var(--muted)}.wide-field{grid-column:1/-1}
.dialog-footer>span{margin-right:auto;color:var(--muted);font-size:15px}.settings-error{margin:12px 24px}
@media(max-width:650px){.settings-layout{display:flex;flex-direction:column;min-height:0}.settings-layout nav{flex-direction:row;overflow-x:auto;flex-shrink:0;border-right:0;border-bottom:1px solid var(--line);padding:10px}.settings-layout nav button{font-size:15px;flex-shrink:0;width:auto}.settings-content{padding:20px}.settings-fields{grid-template-columns:minmax(0,1fr);gap:20px}.settings-fields label{font-size:16px}.dialog-footer{flex-wrap:wrap}.dialog-footer>span{width:100%}}
</style>
