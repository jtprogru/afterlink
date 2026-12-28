// Локальная демонстрация собранной SPA. В рабочем образе вместо Vite — Nginx.
import { once } from 'node:events'
import { createServer } from 'node:net'
import { resolve } from 'node:path'
import { startAPI } from '../tests/e2e/api.mjs'
import { preview } from 'vite'

export async function demo({library='corpus'}={}) {
  const host='127.0.0.1'
  const socket=createServer().listen(0,host)
  await once(socket,'listening')
  const {port}=socket.address()
  await new Promise(done=>socket.close(done))
  const api=await startAPI(resolve(import.meta.dirname,'../dist/ui-demo'),library,port)
  let server
  async function close(){
    try { await server?.close() } finally { await api.close() }
  }
  try {
    const target={target:api.origin,changeOrigin:false}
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
