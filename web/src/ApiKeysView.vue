<script setup lang="ts">
import {computed,nextTick,ref} from 'vue'
import {api,type Command} from './api'
type Row=Record<string,any>
const props=defineProps<{server:string;rows:Row[];commands:Command[];loading:boolean}>()
const emit=defineEmits<{refresh:[];unauthorized:[message:string]}>()
const created=ref(false),copyNotice=ref('')
const has=(n:string)=>props.commands.some(c=>c.name===n)
const rows=computed(()=>props.rows||[]), dialog=ref<HTMLDialogElement|null>(null),mode=ref<'add'|'delete'>('add'),selected=ref<Row|null>(null),scope=ref('read'),lifetime=ref('14'),token=ref(''),error=ref(''),busy=ref(false),revealed=ref<string|null>(null)
function clearSecret(){token.value='';revealed.value=null;created.value=false;copyNotice.value=''}
function date(v:any){if(v==='0'||v===0)return '永久有效';return Number(v)>0?new Date(Number(v)*1000).toLocaleString():'到期时间未知'}
async function copy(){try{await navigator.clipboard.writeText(token.value);copyNotice.value='已复制'}catch{revealed.value=token.value;copyNotice.value='请选中后手动复制';await nextTick();const el=dialog.value?.querySelector<HTMLInputElement>('.api-key-secret input');el?.focus();el?.select()}}
function open(m:'add'|'delete',row?:Row){clearSecret();mode.value=m;selected.value=row||null;scope.value='read';lifetime.value='14';token.value='';error.value='';revealed.value=null;dialog.value?.showModal()}
function close(){if(!busy.value)dialog.value?.close()}
async function save(){
 if(busy.value||created.value||!has(mode.value==='delete'?'apikeydel':'apikeyadd'))return
 busy.value=true;error.value=''
 try{
  if(mode.value==='delete'){await api(`/servers/${props.server}/commands/apikeydel`,'POST',{params:{id:String(selected.value?.id||selected.value?.apikeyid)}});emit('refresh');dialog.value?.close();return}
  const days=Number(lifetime.value);if(!/^\d+$/.test(lifetime.value)||!Number.isInteger(days)||days<0||days>2147483647)throw new Error('有效期须为 0 至 2147483647 天')
  const result=await api<{rows:Row[]}>(`/servers/${props.server}/commands/apikeyadd`,'POST',{params:{scope:scope.value,lifetime:String(days)}});created.value=true;token.value=String(result.rows?.[0]?.token||result.rows?.[0]?.apikey||'');revealed.value=token.value||null;if(!token.value)error.value='请求成功，但服务器未返回密钥；请刷新列表核对，撤销该条记录后再重新创建。';emit('refresh')
 }catch(e:any){error.value=e.message||'操作失败';if(e.status===401)emit('unauthorized',error.value)}finally{busy.value=false}
}
</script>
<template>
<section class="api-keys-view" aria-label="API 密钥管理"><div class="credentials-toolbar"><div><h2>API 密钥</h2><p class="muted">用于 TeamSpeak WebQuery，继承保存的 Query 账号权限，与面板登录无关。密钥明文仅在创建时返回，请及时保存。</p></div><button v-if="has('apikeyadd')" class="primary" @click="open('add')">创建 API 密钥</button></div>
<p v-if="loading" role="status">正在读取 API 密钥…</p><p v-if="!loading&&!rows.length" class="empty-inline">当前没有 API 密钥。</p><div class="api-key-list"><article v-for="row in rows" :key="row.id||row.apikeyid" class="api-key-row"><div><strong>{{row.scope||'未标注范围'}}</strong><span> {{date(row.expires_at)}}</span><code>密钥 #{{row.id}} · 明文仅创建时可见</code></div><button v-if="has('apikeydel')" class="danger-text" @click="open('delete',row)">撤销</button></article></div>
<dialog :class="{'adaptive-dialog':mode!=='delete'}" ref="dialog" aria-labelledby="api-key-title" @cancel.prevent="close" @close="clearSecret"><form @submit.prevent="save"><header class="dialog-heading"><h2 id="api-key-title">{{mode==='add'?'创建 API 密钥':'撤销 API 密钥'}}</h2><button type="button" aria-label="关闭" :disabled="busy" @click="close">×</button></header><div class="dialog-body"><template v-if="mode==='add'"><label>权限范围<select v-model="scope" :disabled="busy||created"><option value="read">只读</option><option value="write">读写</option><option value="manage">管理</option></select></label><label>有效期（天）<input v-model="lifetime" inputmode="numeric" pattern="[0-9]+" required :disabled="busy||created"></label><p class="form-hint">0 表示永久有效。密钥只在创建成功后显示一次。</p><div v-if="token" class="api-key-secret"><strong>请立即保存</strong><input readonly :type="revealed?'text':'password'" :value="token" aria-label="新建 API 密钥" autocomplete="off"><button type="button" @click="revealed=revealed?null:token">{{revealed?'隐藏':'显示'}}</button><button type="button" @click="copy">复制密钥</button><p v-if="copyNotice" role="status">{{copyNotice}}</p></div></template><template v-else><p>确定撤销此 API 密钥？撤销后使用它的自动化程序会立即失效。</p></template><p v-if="error" class="error" role="alert">{{error}}</p></div><footer class="dialog-footer"><button type="button" :disabled="busy" @click="close">{{created?'完成':'取消'}}</button><button v-if="!created" class="primary" :disabled="busy">{{busy?'正在处理…':mode==='add'?'创建':'确认撤销'}}</button></footer></form></dialog></section>
</template>
<style scoped>
.api-keys-view{max-width:920px}.credentials-toolbar{display:flex;align-items:end;justify-content:space-between;gap:20px;margin-bottom:22px}.credentials-toolbar h2{margin:0 0 6px}.api-key-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.api-key-row{display:flex;align-items:center;justify-content:space-between;gap:16px;padding:18px 20px}.api-key-row+.api-key-row{border-top:1px solid var(--line)}.api-key-row strong{font-size:17px}.api-key-row span{color:var(--muted);font-size:14px;margin-left:8px}.api-key-row code{display:block;color:var(--muted);margin-top:8px}.api-key-secret{display:grid;gap:10px;padding:14px;background:var(--accent-soft);border:1px solid var(--accent);border-radius:8px}.api-key-secret code{overflow-wrap:anywhere;user-select:all}.api-key-secret button{justify-self:start}@media(max-width:640px){.credentials-toolbar{align-items:stretch;flex-direction:column}.api-key-row{align-items:flex-start;flex-direction:column}}
</style>
