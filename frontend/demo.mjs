// Локальная демонстрация собранной SPA. В рабочем образе вместо Vite — Nginx.
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, realpath, rm } from 'node:fs/promises'
import { createServer } from 'node:net'
import { tmpdir } from 'node:os'
import { join, resolve } from 'node:path'
import { createInterface } from 'node:readline'
import { preview } from 'vite'

export async function demo({freezeTime=false,library='corpus'}={}) {
  const host='127.0.0.1'
  const socket=createServer().listen(0,host)
  await once(socket,'listening')
  const {port}=socket.address()
  await new Promise(done=>socket.close(done))
  const cwd=await mkdtemp(join(await realpath(tmpdir()),'afterlink-e2e-'))
  const api=spawn(resolve(import.meta.dirname,'../dist/ui-demo'),['-test.run=^TestUIStandalone$','-test.timeout=0'],{
    cwd,stdio:['pipe','pipe','inherit'],env:{TMPDIR:tmpdir(),AFTERLINK_UI_PORT:String(port),AFTERLINK_E2E_PARENT:cwd,AFTERLINK_E2E_LIBRARY:library,AFTERLINK_E2E_FREEZE_TIME:freezeTime?'1':'0'},
  })
  let server
  async function close(){
    await server?.close()
    if(api.pid && api.exitCode===null && !api.signalCode) {
      const stopped=once(api,'exit')
      api.stdin.end()
      await stopped
    }
    await rm(cwd,{recursive:true,force:true})
    if(api.pid && api.exitCode!==0) throw Error(`Тестовый API завершился с ошибкой: ${api.signalCode || api.exitCode}`)
  }
  try {
    const lines=createInterface({input:api.stdout})
    const [line]=await Promise.race([once(lines,'line'),once(api,'exit').then(()=>{throw Error('Не запущен API')})])
    if(!/^API http:\/\/127\.0\.0\.1:\d+$/.test(line)) throw Error('Нет адреса API')
    lines.on('line',line=>{if(line!=='PASS') console.error(line)})
    const target={target:line.slice(4),changeOrigin:false}
    server=await preview({root:import.meta.dirname,preview:{host,port,strictPort:true,cors:false,
      headers:{'Referrer-Policy':'no-referrer','Cache-Control':'no-store','Content-Security-Policy':"default-src 'none'; script-src 'self'; style-src 'self'; font-src 'self'; img-src 'self'; connect-src 'self'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"},
      proxy:{'/api/':target,'/healthz':target,'^/articles/[^/]+/(snapshots/[^/]+/)?(files|assets)/':target},
    }})
    return {origin:`http://${host}:${port}`,close}
  } catch(e){await close();throw e}
}
if(import.meta.main){
  const app=await demo()
  console.log(`Afterlink: ${app.origin} · Временные данные. Для остановки нажмите Ctrl+C.`)
  for(const signal of ['SIGINT','SIGTERM'])process.once(signal,()=>app.close())
}
