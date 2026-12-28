// Процесс тестового API: только временный каталог и параметры сценария, без окружения владельца.
import { spawn } from 'node:child_process'
import { once } from 'node:events'
import { mkdtemp, rm } from 'node:fs/promises'
import { tmpdir } from 'node:os'
import { join } from 'node:path'
import { createInterface } from 'node:readline'

export async function startAPI(bin, library, publicPort = 0) {
  const cwd = await mkdtemp(join(tmpdir(), 'afterlink-e2e-'))
  const api = spawn(bin, ['-test.run=^TestUIStandalone$', '-test.timeout=0'], {
    cwd, stdio: ['pipe', 'pipe', 'inherit'],
    env: { TMPDIR: cwd, AFTERLINK_UI_PORT: String(publicPort), AFTERLINK_E2E_LIBRARY: library },
  })
  const lines = createInterface({ input: api.stdout })
  lines.on('line', line => { if (!line.startsWith('API ') && line !== 'PASS') console.error(line) })
  const stopped = once(api, 'exit')
  async function ready() {
    const [line] = await Promise.race([once(lines, 'line'), stopped])
    if (!/^API http:\/\/127\.0\.0\.1:\d+$/.test(line)) throw Error(`Не запущен тестовый API: ${line}`)
    return line.slice(4)
  }
  async function close() {
    try {
      if (!api.pid) return
      api.stdin.end()
      const [code, signal] = await stopped
      if (code !== 0) throw Error(`Тестовый API завершился с ошибкой: ${signal || code}`)
    } finally { await rm(cwd, { recursive: true, force: true }) }
  }
  try {
    const origin = await ready()
    async function restart() {
      const address = ready()
      api.stdin.write('restart\n')
      if (await address !== origin) throw Error('Адрес API изменился')
    }
    return { origin, restart, close }
  } catch (e) { await close(); throw e }
}
