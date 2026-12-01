<script setup lang="ts">
import {computed,onUnmounted,ref,watch} from 'vue'
import {api,downloadChannelFile,uploadChannelFile,type Command,type Grant} from './api'
import Icon from './Icon.vue'
type Channel={value:string,label:string,parent?:string}
type Entry={name:string,size:string,type:string,datetime?:string}
const props=defineProps<{server:string,commands:Command[],grants:Grant[],revision:number}>()
const emit=defineEmits<{unauthorized:[message:string]}>()
const channels=ref<Channel[]>([]),cid=ref(''),directory=ref('/'),password=ref(''),entries=ref<Entry[]>([]),loading=ref(false),busy=ref(false),error=ref(''),notice=ref(''),search=ref(''),limit=ref(100)
const form=ref<'mkdir'|'rename'|'delete'|''>(''),original=ref(''),name=ref(''),destination=ref(''),destinationPassword=ref('')
const upload=ref<{name:string,sent:number,total:number,index:number,count:number}|null>(null)
let readController:AbortController|undefined,channelController:AbortController|undefined,abortUpload:(()=>void)|undefined,epoch=0
function allowed(cap:string,id:string){return props.grants.some(g=>(!g.server_id||g.server_id===props.server)&&(!g.channel_id||String(g.channel_id)===id)&&(g.capabilities.includes('*')||g.capabilities.includes(cap)))}
const canRead=computed(()=>allowed('files.read',cid.value)),canWrite=computed(()=>allowed('files.manage',cid.value))
const visible=computed(()=>entries.value.filter(e=>e.name.toLowerCase().includes(search.value.toLowerCase())).sort((a,b)=>Number(a.type)-Number(b.type)||a.name.localeCompare(b.name)).slice(0,limit.value))
const crumbs=computed(()=>[{name:'根目录',path:'/'},...directory.value.split('/').filter(Boolean).map((name,i,parts)=>({name,path:'/'+parts.slice(0,i+1).join('/')}))])
function join(name:string){return (directory.value==='/'?'':directory.value)+'/'+name}
function size(value:string|number){const n=Number(value);if(!Number.isFinite(n))return '—';if(n<1024)return n+' B';if(n<1048576)return (n/1024).toFixed(1)+' KiB';return (n/1048576).toFixed(1)+' MiB'}
function channelName(c:Channel){const parts=[c.label],seen=new Set([c.value]);let parent=c.parent;while(parent&&parent!=='0'&&!seen.has(parent)){seen.add(parent);const p=channels.value.find(v=>v.value===parent);if(!p)break;parts.unshift(p.label);parent=p.parent}return parts.join(' / ')}
function fail(e:any){if(e.name==='AbortError')return;if(e.status===401)emit('unauthorized',e.message);error.value=e.message}
function reset(){epoch++;abortUpload?.();abortUpload=undefined;upload.value=null;form.value='';readController?.abort();error.value='';notice.value='';entries.value=[];loading.value=false;limit.value=100}
async function loadChannels(){reset();channelController?.abort();channelController=new AbortController();const signal=channelController.signal;channels.value=[];cid.value='';directory.value='/';password.value='';try{const data=await api<Channel[]>(`/servers/${props.server}/options/channels`,'GET',undefined,signal);if(signal.aborted)return;channels.value=data.filter(c=>allowed('files.read',c.value)||allowed('files.manage',c.value));if(allowed('files.read','0')||allowed('files.manage','0'))channels.value.unshift({value:'0',label:'服务器文件（图标等）'});cid.value=channels.value.find(c=>c.value!=='0')?.value||channels.value[0]?.value||''}catch(e){if(!signal.aborted)fail(e)}}
async function read(preserveError=false){readController?.abort();readController=new AbortController();const signal=readController.signal;entries.value=[];if(!cid.value||!canRead.value)return;loading.value=true;if(!preserveError)error.value='';try{const data=await api<{rows:Entry[]}>(`/servers/${props.server}/commands/ftgetfilelist`,'POST',{params:{cid:cid.value,path:directory.value,cpw:password.value}},signal);if(!signal.aborted)entries.value=data.rows.filter(e=>e.name&&e.name!=='.'&&e.name!=='..')}catch(e){if(!signal.aborted)fail(e)}finally{if(!signal.aborted)loading.value=false}}
watch(()=>props.server,loadChannels,{immediate:true})
watch(()=>props.revision,()=>read())
watch(cid,()=>{reset();directory.value='/';password.value='';read()})
watch(directory,()=>{form.value='';limit.value=100;read()})
watch(search,()=>limit.value=100)
function edit(kind:'mkdir'|'rename'|'delete',entry?:Entry){form.value=kind;original.value=entry?.name||'';name.value=entry?.name||'';destination.value=cid.value;destinationPassword.value='';error.value=''}
async function save(){
 const current=epoch,server=props.server,channel=cid.value
 if(form.value!=='delete'&&(!name.value.trim()||/[\\/:\u0000-\u001f]/.test(name.value)||['.','..'].includes(name.value))){error.value='请输入有效名称，不要包含路径分隔符';return}
 let command='',params:Record<string,string>={cid:channel,cpw:password.value}
 if(form.value==='mkdir'){command='ftcreatedir';params.dirname=join(name.value)}
 if(form.value==='delete'){command='ftdeletefile';params.name=join(original.value)}
 if(form.value==='rename'){command='ftrenamefile';params.oldname=join(original.value);params.newname=destination.value===channel?join(name.value):'/'+name.value;if(destination.value!==channel){params.tcid=destination.value;params.tcpw=destinationPassword.value}}
 busy.value=true;error.value=''
 try{await api(`/servers/${server}/commands/${command}`,'POST',{params});if(current!==epoch)return;form.value='';notice.value='文件操作已完成';await read()}catch(e){if(current===epoch)fail(e)}finally{busy.value=false}
}
async function selectFiles(event:Event){
 const input=event.target as HTMLInputElement,files=Array.from(input.files||[]);input.value='';if(!files.length)return
 const current=epoch,server=props.server,channel=cid.value,pw=password.value
 error.value='';notice.value=''
 try{for(let index=0;index<files.length;index++){
  if(current!==epoch)return
  const file=files[index]!
  upload.value={name:file.name,sent:0,total:file.size,index:index+1,count:files.length}
  const task=uploadChannelFile(server,channel,join(file.name),pw,file,(sent,total)=>{if(current===epoch&&upload.value){upload.value.sent=sent;upload.value.total=total}});abortUpload=task.abort;await task.done
 };if(current===epoch)notice.value=`已上传 ${files.length} 个文件，服务器已确认长度`}
 catch(e:any){if(current===epoch){if(e.name==='AbortError')notice.value='上传已取消；如有未完成文件，可在列表中删除';else fail(e)}}
 finally{if(current===epoch){upload.value=null;abortUpload=undefined;await read(true)}}
}
onUnmounted(()=>{reset();channelController?.abort()})
</script>
<template>
 <section class="files-workspace" aria-label="频道文件管理">
  <div class="file-location"><label>文件所在频道<select v-model="cid" :disabled="busy||!!upload" aria-label="文件所在频道"><option v-if="!channels.length" value="">暂无授权频道</option><option v-for="c in channels" :key="c.value" :value="c.value">{{channelName(c)}}</option></select></label><form @submit.prevent="read()"><label>频道密码 <small>按需填写</small><input v-model="password" type="password" autocomplete="off" :disabled="!!upload" aria-label="文件频道密码"></label><button type="submit" :disabled="loading||busy||!!upload">打开 / 刷新</button></form></div>
  <div class="file-breadcrumbs" role="navigation" aria-label="文件目录"><template v-for="(crumb,i) in crumbs" :key="crumb.path"><span v-if="i" aria-hidden="true">/</span><button :aria-current="crumb.path===directory?'page':undefined" :disabled="busy||!!upload" @click="directory=crumb.path">{{crumb.name}}</button></template></div>
  <div class="file-toolbar"><label class="file-search">筛选文件<input v-model="search" type="search" placeholder="文件名" aria-label="筛选文件"></label><template v-if="canWrite&&cid"><label class="primary file-upload" :class="{disabled:upload||busy}"><input type="file" multiple :disabled="!!upload||busy" @change="selectFiles"><Icon name="plus" :size="18"/>选择文件上传</label><button class="secondary" :disabled="busy||!!upload" @click="edit('mkdir')">新建目录</button></template></div>
  <p class="muted">同名上传不会覆盖已有文件。下载进度可在浏览器下载列表中查看。</p>
  <p v-if="error" class="error" role="alert">{{error}}</p><p v-if="notice" class="notice" role="status">{{notice}}</p>
  <div v-if="upload" class="file-progress" role="status"><strong>{{upload.name}}</strong><span>{{upload.index}} / {{upload.count}} · {{size(upload.sent)}} / {{size(upload.total)}}</span><progress :value="upload.sent" :max="upload.total||1" aria-label="文件上传进度"></progress><span>{{upload.sent>=upload.total?'正在等待服务器确认…':'正在上传…'}}</span><button @click="abortUpload?.()">取消上传</button></div>
  <form v-if="form" class="file-edit" @submit.prevent="save"><h3>{{form==='mkdir'?'新建目录':form==='rename'?'重命名或移动':'删除文件'}}</h3><p v-if="form==='delete'">确认删除「{{original}}」？此操作无法撤销。</p><template v-else><label>名称<input v-model="name" required :disabled="busy" aria-label="文件操作名称"></label><template v-if="form==='rename'"><label>目标频道<select v-model="destination" :disabled="busy"><option v-for="c in channels.filter(c=>allowed('files.manage',c.value))" :key="c.value" :value="c.value">{{channelName(c)}}</option></select></label><p v-if="destination!==cid" class="muted">移动到目标频道的根目录。</p><label v-if="destination!==cid">目标频道密码<input v-model="destinationPassword" type="password" autocomplete="off" :disabled="busy"></label></template></template><div class="file-edit-actions"><button type="submit" :class="form==='delete'?'danger-text':'primary'" :disabled="busy">{{busy?'正在处理…':form==='delete'?'确认删除':'保存'}}</button><button type="button" :disabled="busy" @click="form=''">取消</button></div></form>
  <p v-if="loading" role="status">正在读取文件目录…</p><p v-else-if="!canRead&&cid" class="empty-inline">此账号没有该频道的文件查看权限。</p><div v-else-if="!visible.length&&!error" class="empty-inline">{{search?'没有匹配的文件':'目录为空'}}</div>
  <div v-else class="file-list"><article v-for="entry in visible" :key="entry.name" class="file-row"><Icon :name="entry.type==='0'?'folder':'file'" :size="22"/><div class="file-name"><button v-if="entry.type==='0'" :disabled="busy||!!upload" @click="directory=join(entry.name)">{{entry.name}}</button><strong v-else>{{entry.name}}</strong><small>{{entry.type==='0'?'目录':size(entry.size)}}<template v-if="entry.datetime"> · {{new Date(Number(entry.datetime)*1000).toLocaleString()}}</template></small></div><div class="file-row-actions"><button v-if="entry.type!=='0'&&canRead" @click="downloadChannelFile(server,cid,join(entry.name),password)">下载</button><button v-if="canWrite" :disabled="busy||!!upload" @click="edit('rename',entry)">重命名 / 移动</button><button v-if="canWrite" class="danger-text" :disabled="busy||!!upload" @click="edit('delete',entry)">删除</button></div></article></div>
  <button v-if="entries.filter(e=>e.name.toLowerCase().includes(search.toLowerCase())).length>limit" class="secondary" @click="limit+=100">显示更多文件</button>
 </section>
</template>
<style scoped>
.files-workspace{max-width:1500px}.file-location,.file-location form,.file-toolbar,.file-breadcrumbs,.file-edit-actions{display:flex;align-items:end;gap:12px;flex-wrap:wrap;margin:16px 0}.file-location>label{flex:1;min-width:240px}.file-location select,.file-location input{width:100%}.file-location form{margin:0}.file-location small{color:var(--muted)}.file-breadcrumbs{align-items:center;gap:6px}.file-breadcrumbs button{min-height:44px;overflow-wrap:anywhere}.file-breadcrumbs [aria-current]{color:var(--accent)}.file-search{flex:1;min-width:210px}.file-search input{width:100%}.file-upload{position:relative;display:flex;align-items:center;gap:8px;min-height:44px;padding:10px 16px;border-radius:8px;cursor:pointer;overflow:hidden}.file-upload input{position:absolute;inset:0;opacity:0;width:100%;height:100%;cursor:pointer}.file-upload:focus-within{outline:2px solid var(--accent);outline-offset:3px}.file-upload.disabled{opacity:.5}.file-list{border:1px solid var(--line);border-radius:12px;overflow:hidden}.file-row{display:flex;align-items:center;gap:14px;padding:16px}.file-row+.file-row{border-top:1px solid var(--line)}.file-name{flex:1;min-width:0}.file-name strong,.file-name button{font-size:17px;overflow-wrap:anywhere;text-align:left}.file-name small{display:block;font-size:13px;color:var(--muted);margin-top:5px}.file-row-actions{display:flex;gap:8px;flex-wrap:wrap}.file-row-actions button{min-height:44px}.file-progress,.file-edit{border:1px solid var(--line);border-radius:12px;background:var(--hover);padding:20px;margin:20px 0}.file-progress{display:grid;grid-template-columns:1fr auto;gap:12px}.file-progress progress{grid-column:1/-1;width:100%;accent-color:var(--accent)}.file-progress strong{overflow-wrap:anywhere;min-width:0}.file-edit>label{display:block;max-width:550px;margin:12px 0}.file-edit input,.file-edit select{width:100%}@media(max-width:640px){.file-location>label,.file-location form,.file-location form label{width:100%}.file-location form{align-items:end}.file-row{display:grid;grid-template-columns:22px minmax(0,1fr);gap:10px;padding:12px}.file-row-actions{grid-column:2;min-width:0}.file-name strong,.file-name button{font-size:16px}.file-progress{padding:12px}.file-edit{padding:16px}}
</style>
