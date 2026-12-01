export type Grant = { role_id: string; name: string; server_id: string; channel_id: number; capabilities: string[] }
export type Session = { user: { id: string; username: string; disabled: boolean }; grants: Grant[]; csrf: string }
export type Server = { id: string; name: string; query_address: string; voice_address: string; virtual_server_id: number; query_username: string; has_password: boolean; identity_login: boolean }
export type CommandField = {name: string; label: string; required?: boolean; secret?: boolean; section?: string; input?: string; hint?: string; options?: [string,string][]}
export type Command = { name: string; label: string; domain: string; capability: string; write: boolean; fields: CommandField[] | null }
export type Appearance = { mode: 'system' | 'light' | 'dark'; color: string; background: 'neutral' | 'slate' | 'sand' | 'forest' }
export type AppearanceResponse = { appearance: Appearance | null }
let csrf = ''
export function musicSource(ref:{provider:string,id:string}) {
  const id=encodeURIComponent(ref.id)
  const sources:Record<string,[string,string]>={bilibili:['B站',`https://www.bilibili.com/video/${ref.id.split(':')[0]}?p=${ref.id.split(':')[1]||'1'}`],bandcamp:['Bandcamp',`https://${ref.id}`],radio:['广播电台',''],spotify:['Spotify',`https://open.spotify.com/track/${id}`],kuwo:['酷我音乐',`https://www.kuwo.cn/play_detail/${id}`],qq:['QQ 音乐',`https://y.qq.com/n/ryqq/songDetail/${id}`],kugou:['酷狗音乐',`https://www.kugou.com/song/#hash=${id}`],youtube:['YouTube',`https://www.youtube.com/watch?v=${id}`],youtube_music:['YouTube Music',`https://music.youtube.com/watch?v=${id}`],soundcloud:['SoundCloud',`https://soundcloud.com/${ref.id.split('/').map(encodeURIComponent).join('/')}`]}
  return sources[ref.provider]||[ref.provider,'']
}
export function setSession(session: Session | null) { csrf = session?.csrf || '' }
export async function api<T = any>(path: string, method = 'GET', body?: unknown, signal?: AbortSignal): Promise<T> {
  const response = await fetch('/api' + path, {
    method, signal, credentials: 'same-origin',
    headers: { 'Content-Type': 'application/json', ...(csrf ? {'X-CSRF-Token': csrf} : {}) },
    body: body === undefined ? undefined : JSON.stringify(body),
  })
  const data = await response.json().catch(() => ({error: `请求失败 (${response.status})`}))
  if (!response.ok) { const error = Object.assign(new Error(data.error || '操作失败'), {status: response.status}); throw error }
  return data
}

export function uploadChannelFile(server:string,cid:string,name:string,password:string,file:File,progress:(sent:number,total:number)=>void){
 const xhr=new XMLHttpRequest()
 const done=new Promise<void>((resolve,reject)=>{
  xhr.open('POST',`/api/servers/${encodeURIComponent(server)}/files/upload?${new URLSearchParams({cid,name})}`)
  xhr.setRequestHeader('X-CSRF-Token',csrf);xhr.setRequestHeader('X-Channel-Password',encodeURIComponent(password));xhr.setRequestHeader('Content-Type','application/octet-stream')
  xhr.upload.onprogress=e=>progress(e.loaded,e.lengthComputable?e.total:file.size)
  xhr.onload=()=>{let result:any;try{result=JSON.parse(xhr.responseText)}catch{};if(xhr.status>=200&&xhr.status<300)resolve();else reject(Object.assign(new Error(result?.error||`上传失败 (${xhr.status})`),{status:xhr.status}))}
  xhr.onerror=()=>reject(new Error('上传连接中断，请检查网络后刷新文件列表'))
  xhr.onabort=()=>reject(new DOMException('上传已取消','AbortError'))
  xhr.send(file)
 })
 return {done,abort:()=>xhr.abort()}
}
export function downloadChannelFile(server:string,cid:string,name:string,password:string){
 const form=document.createElement('form');form.method='POST';form.action=`/api/servers/${encodeURIComponent(server)}/files/download`;form.target='_blank';form.rel='noopener';form.hidden=true
 for(const [key,value] of Object.entries({cid,name,password,csrf})){const field=document.createElement('input');field.type='hidden';field.name=key;field.value=value;form.append(field)}
 document.body.append(form);form.submit();form.remove()
}
