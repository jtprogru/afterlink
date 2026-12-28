import { nextTick, reactive, ref, shallowRef, watch } from 'vue'

export const caps = reactive({ add:false, inbox:false, reactions:false, directFeeds:false, sources:false, processing:false, deleteArticle:false, deleteFeed:false, readOnly:false, simulated:false })
export const busy = ref(false), loading = ref(false), error = ref(''), message = ref('')
export const intervalSeconds = ref(5), lastUpdate = ref(0)
export const route = ref(location.pathname + location.search + location.hash)
export const theme = ref('auto')
export interface Paging { Page:number; Size:number; HasNext:boolean; Total?:number|null }
interface Result {
  screen?:string; title?:string; data?:{ Canonical?:string; Paging?:Paging }; target?:string; message?:string; back?:string
  error?:{code:string;message:string;action?:string}
}
export const screen = shallowRef<Result>({})
export const screenKey = ref('')
const prefix = '/api/ui/v1'
let token = '', etag = '', reading:AbortController|undefined
let timer:number|undefined
let updateFailed=false

export function preference(key:string, value?:string) {
  try {
    if (value === undefined) return localStorage.getItem(key)
    localStorage.setItem(key, value)
  } catch { /* Хранение настроек необязательно. */ }
}
export function useView(key:string) {
  const saved = preference(key+'View')
  const view = ref<'list'|'compact'|'grid'>(saved==='grid'||saved==='compact'?saved:'list')
  watch(view,v=>preference(key+'View',v))
  return view
}
export function date(value?:number|string|null) {
  if (typeof value==='string' && /^\d{4}-\d\d-\d\d/.test(value)) return value.slice(0,10).split('-').reverse().join('.')
  return value == null || value==='' ? 'Нет данных' : new Date(value).toLocaleDateString('ru-RU')
}
export function time(value?:number|string|null) {
  return value == null || value==='' ? 'Нет данных' : new Date(value).toLocaleString('ru-RU',{year:'numeric',month:'2-digit',day:'2-digit',hour:'2-digit',minute:'2-digit',second:'2-digit',timeZoneName:'short'})
}
export function href(changes:Record<string,string|number|null>,base=route.value) {
  const u=new URL(base,location.origin)
  for(const [k,v] of Object.entries(changes)) {
    if(v===null) u.searchParams.delete(k); else u.searchParams.set(k,String(v))
  }
  return u.pathname+u.search
}
const pages = /^\/(?:catalog|collection|inbox|sources|processing|search(?:\/[a-f0-9]{64}\/\d+\/blocks\/\d+)?|articles\/[a-f0-9]{64}(?:\/(?:snapshots\/\d+\/)?read)?)?$/
function internal(path:string) {
  if(!path.startsWith('/') || path.startsWith('//') || /[\\\r\n]/.test(path)) return false
  const u=new URL(path,location.origin)
  return u.origin===location.origin && pages.test(u.pathname) && !u.searchParams.has('csrf')
}
function endpoint(path:string) {
  const u=new URL(path,location.origin)
  if(!/^\/(articles|search)\//.test(u.pathname) || !internal(u.searchParams.get('return') || '')) u.searchParams.delete('return')
  const anchor=/^#(batch|job|snapshot)-(-?\d+)$/.exec(u.hash)
  if(anchor && (u.pathname==='/processing' && anchor[1]!=='snapshot' || u.pathname.startsWith('/articles/') && anchor[1]==='snapshot')) u.searchParams.set(anchor[1],anchor[2])
  return prefix+(u.pathname==='/'?'/dashboard':u.pathname)+u.search
}
function viewKey(path:string) {
  // Страницы справочника внутри фильтров не заменяют список находок и его черновик.
  return path.startsWith('/inbox?') ? href({subscriptions:null},path) : path
}
function closeDialogs(){
  document.querySelectorAll<HTMLElement>(':popover-open').forEach(p=>p.hidePopover())
  document.querySelectorAll<HTMLDialogElement>('dialog[open]').forEach(d=>d.close())
}
function schedule(){
  clearTimeout(timer)
  if (!document.hidden && !busy.value && !loading.value && screen.value.screen==='processing' && intervalSeconds.value>0)
    timer=window.setTimeout(()=>load(true),intervalSeconds.value*1000)
}
watch(intervalSeconds,schedule)
async function bootstrap() {
  const response=await fetch(prefix+'/bootstrap',{mode:'same-origin',redirect:'error',signal:AbortSignal.timeout(15000)})
  if(!response.ok) throw Error()
  const b=await response.json()
  if(b.version!==1 || !b.csrf || !b.capabilities) throw Error()
  token=b.csrf
  Object.assign(caps,b.capabilities)
  theme.value=b.theme
}

async function load(background=false, restore=false, preview?:string):Promise<void> {
  clearTimeout(timer)
  reading?.abort()
  const request = reading = new AbortController()
  const path=preview ?? route.value
  if(!background) {loading.value=true;error.value='';etag='';updateFailed=false}
  try {
    if(!token) await bootstrap()
    if(request.signal.aborted) return
    if(!internal(path)) {error.value='Страница не найдена.';screen.value={};return}
    const response=await fetch(endpoint(path),{mode:'same-origin',redirect:'error',signal:AbortSignal.any([request.signal,AbortSignal.timeout(20000)]),headers:background&&etag?{'If-None-Match':etag}:{}})
    if(request.signal.aborted) return
    if(response.status===304){
      if(updateFailed) {error.value='';updateFailed=false}
      lastUpdate.value=Date.now();return
    }
    const result:Result=await response.json()
    if(request.signal.aborted) return
    if(result.target && internal(result.target) && result.target!==path) return await go(result.target,true)
    if(!response.ok && (!result.screen || preview)){
      if(!background && !preview)screen.value={}
      updateFailed=background
      error.value=result.error?.message||'Не удалось открыть страницу.';etag='';return
    }
    if(!result.screen || !result.data) throw Error()
    if(preview) setRoute(preview)
    let canonical=result.data.Canonical
    const page=result.data.Paging?.Page
    if(!canonical && page && new URLSearchParams(location.search).has('page')) canonical=href({page},path)
    if(canonical && internal(canonical)) {
      route.value=canonical + location.hash
      history.replaceState(history.state,'',route.value)
    }
    etag=response.headers.get('etag')||''
    screen.value=result
    screenKey.value=result.screen==='processing'?'processing':viewKey(route.value)
    if(!background || updateFailed || result.error) error.value=result.error?.message||''
    updateFailed=background && !response.ok
    lastUpdate.value=Date.now()
    await nextTick()
    if(request.signal.aborted) return
    const title=result.screen==='processing' ? document.querySelector('main h1')?.textContent : result.title
    document.title=`${title || 'Библиотека'} · Afterlink`
    if(background) return
    if(restore && typeof history.state?.y==='number') {
      if(history.state.link) document.getElementById(history.state.link)?.focus({preventScroll:true})
      window.scrollTo(0,history.state.y)
    } else if(!document.querySelector('dialog[open]')) {
      const target=document.getElementById(location.hash.slice(1))
      const focus = result.screen==='processing' && target instanceof HTMLAnchorElement ? target : document.getElementById('main')
      focus?.focus({preventScroll:true})
      if(target) target.scrollIntoView({block:'center'}); else window.scrollTo(0,0)
    }
  } catch {
    if(request.signal.aborted) return
    if(!background && !preview)screen.value={}
    updateFailed=background
    error.value=background?'Не удалось обновить данные. Показаны последние доступные сведения.':'Нет связи с API или версия интерфейса несовместима. Повторите загрузку.'
    etag=''
  } finally {
    if(reading===request) {
      loading.value=false;reading=undefined;schedule()
      if(preview && error.value) {
        await nextTick()
        document.querySelector('dialog[open] [role=alert]')?.scrollIntoView({block:'nearest'})
      }
    }
  }
}
function setRoute(path:string,replace=false,link='') {
  if(!replace && path!==route.value){
    history.replaceState({...history.state,y:window.scrollY,link},'',route.value)
    history.pushState({from:route.value},'',path)
  } else history.replaceState(history.state,'',path)
  message.value='';route.value=path
}
export async function go(path:string,replace=false,link='') {
  if(!internal(path)) path='/catalog'
  const target=new URL(path,location.origin)
  const options=target.pathname==='/inbox' && target.searchParams.has('subscriptions') && viewKey(path)===screenKey.value
  const processing=location.pathname==='/processing' && target.pathname==='/processing'
  // Ошибка расчёта или перелистывания внутри формы не должна уничтожать её черновик.
  if((options || processing) && document.querySelector('dialog[open]')) return load(false,false,path)
  closeDialogs()
  setRoute(path,replace,link)
  await load()
}
export function back(fallback:string) {
  if(history.state?.from && internal(history.state.from)) {history.back(); return}
  const old=screen.value.back
  void go(old && internal(old) ? old : fallback,true)
}
export async function refresh(){ if(!busy.value) await load(!!screen.value.screen) }

export function follow(e:MouseEvent){
  if(e.defaultPrevented || e.button!==0 || e.altKey || e.ctrlKey || e.metaKey || e.shiftKey) return
  const a=(e.target as Element).closest('a')
  if(!(a instanceof HTMLAnchorElement) || a.target || a.hasAttribute('download') || a.origin!==location.origin || !pages.test(a.pathname)) return
  e.preventDefault()
  if(a.getAttribute('href')?.startsWith('#') && document.getElementById(a.hash.slice(1))) {
    closeDialogs();const el=document.getElementById(a.hash.slice(1))!;el.focus();el.scrollIntoView();return
  }
  void go(a.pathname+a.search+a.hash,false,a.id)
}

export async function submit(e:SubmitEvent){
  if(e.defaultPrevented || !(e.target instanceof HTMLFormElement))return
  e.preventDefault()
  if(busy.value || loading.value) return
  const form=e.target
  const action=new URL(e.submitter?.getAttribute('formaction') || form.action,location.href)
  if(action.origin!==location.origin) return
  const body=new FormData(form,e.submitter)
  const fields=new URLSearchParams()
  for(const [key,value] of body) if(typeof value==='string')fields.append(key,value)
  if(form.method.toLowerCase()!=='post'){
    form.closest('dialog')?.close()
    action.search=fields.toString()
    await go(action.pathname+action.search+action.hash);return
  }
  const at=route.value
  const deletingFeed=/^\/feeds\/\d+\/delete$/.test(action.pathname)
  const deletingArticle=/^\/articles\/[a-f0-9]{64}\/delete$/.test(action.pathname)
  const focus=document.activeElement
  const row=form.closest('article.item')
  const neighbor=row?.nextElementSibling || row?.previousElementSibling
  updateFailed=false;error.value='';message.value='';busy.value=true;clearTimeout(timer);reading?.abort()
  // Файлы, приватные URL и подтверждения не переносим в следующую попытку.
  for(const field of form.querySelectorAll<HTMLInputElement>('input[type=file],input[name=feed_url]:not([type=radio]),input[name=confirm]')) {
    if(field.type==='checkbox')field.checked=false;else field.value=''
  }
  try {
    // При mode: 'same-origin' и no-referrer WebKit посылает Origin: null. URL строго локальный.
    const response=await fetch(prefix+action.pathname,{method:'POST',redirect:'error',headers:{'X-CSRF-Token':token},body:form.enctype==='multipart/form-data'?body:fields,signal:AbortSignal.timeout(90000)})
    const result:Result=await response.json()
    if(at!==route.value) return
    if(deletingFeed) {
      // Поиск и страница есть только у клиента. Ошибки разбирает форма с расчётом по ID.
      if(response.status===403){token=''; await bootstrap()}
      if(!response.ok) return response.status
      if(result.target!=='/sources?state=retired') throw Error()
      await go(at,true)
      if(location.pathname==='/sources') message.value=result.message||'Подписка удалена.'
      return response.status
    }
    if(deletingArticle && response.status===503 && result.error?.code==='cleanup_pending') {
      // Ссылка уже удалена, повторять команду нельзя.
      const from=history.state?.from
      await go(typeof from==='string' && /^\/catalog(?:[?#]|$)/.test(from) ? from : '/catalog',true)
      if(location.pathname==='/catalog') message.value=result.error.message
      return
    }
    if(deletingArticle && response.status===404) {
      // Маршрут исчезает при отключении удаления. Проверяем и права, и наличие статьи.
      closeDialogs();token=''
      await load()
      if(at===route.value && !error.value) error.value=result.error?.message||'Удаление недоступно.'
      return
    }
    if(!form.isConnected) {
      await load(true)
      message.value=result.message||result.error?.message||'Проверьте результат действия.'
      return
    }
    // Экран из POST (например, выбор RSS) не соответствует ETag прежнего списка.
    if(result.screen) etag=''
    if(!response.ok){
      if(response.status===403){token=''; await bootstrap()}
      let reason=result.error?.message || 'Не удалось выполнить действие.'
      if(response.status===409 && location.pathname==='/processing') {
        // В ответе команды нет фильтра и номеров страниц открытой вкладки.
        await load(true)
        if(at!==route.value || updateFailed) return response.status
        if(fields.get('mode')==='retry') reason='Список ошибок изменился. Проверьте его и выберите задания заново.'
      }
      error.value=reason
      return response.status
    }
    closeDialogs()
    if(result.screen) {screen.value=result;return}
    if(!result.target || !internal(result.target))throw Error()
    const leavingArchive=location.pathname==='/sources' && new URLSearchParams(location.search).get('state')==='retired' &&
      (action.pathname.endsWith('/restore') || action.pathname.endsWith('/subscriptions'))
    const listTarget=screen.value.screen==='sources' && caps.directFeeds ? '/sources?kind=section' : location.pathname
    const sameList=!leavingArchive && (location.pathname==='/inbox'||location.pathname==='/sources') && result.target===listTarget
    const batchControl=location.pathname==='/processing' && action.pathname.startsWith('/processing/batches/')
    if(sameList || batchControl || result.target===at) {
      await load(true)
      if(document.activeElement===document.body) {
        const item=row?.isConnected ? row : neighbor?.isConnected ? neighbor : null
        const next=item?.querySelector<HTMLElement>('button:not(:disabled),a[href]')
        ;(next || document.getElementById('main'))?.focus()
      }
    }
    else if(deletingArticle && history.state?.from?.startsWith('/catalog')) back('/catalog')
    else await go(result.target,action.pathname!== '/articles' && location.pathname===new URL(result.target,location.origin).pathname)
    message.value=result.message||''
    return response.status
  } catch {
    if(deletingFeed) return 0
    if(at===route.value) error.value='Результат действия неизвестен. Проверьте состояние перед повтором.'
  } finally {
    busy.value=false;schedule()
    if(error.value && at===route.value) {
      await nextTick()
      if(document.activeElement===focus || document.activeElement===document.body) {
        const alert=form.closest('dialog')?.querySelector('[role=alert]') ?? document.querySelector('.ui-error')
        alert?.scrollIntoView({block:'nearest'})
      }
    }
  }
}
export function start(){
  history.scrollRestoration='manual'
  window.addEventListener('popstate',()=>{closeDialogs();message.value='';route.value=location.pathname+location.search+location.hash;void load(false,true)})
  document.addEventListener('visibilitychange',()=>{
    if(document.hidden){
      clearTimeout(timer)
      if(!busy.value && !loading.value)reading?.abort()
    }
    else if(screen.value.screen==='processing' && intervalSeconds.value && !busy.value && !loading.value)void refresh()
  })
  void load(false,true)
}
