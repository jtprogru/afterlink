// Только stdout make docker-backend-logs. Ошибки разбора могут содержать исходную строку.
import assert from 'node:assert/strict'
import { readFileSync } from 'node:fs'

const [storage, scenario, ...ids] = process.argv.slice(2)
const pg = storage === 'postgres'
const text = scenario === 'text'
const ui = pg && !text ? 'ui_api' : 'embedded'
const address = `http://127.0.0.1:${ui === 'ui_api' ? process.env.AFTERLINK_API_PORT : process.env.AFTERLINK_PORT}`
const fields = new Set(`time level msg command component storage event version ui address worker poll_feeds cleanups_resumed
  request_id method surface route action outcome status duration_ms wait_ms bytes_written reason format mode suppressed
  added existing rejected results size batch_id job_id snapshot_id attempts_used max_attempts stage source bytes found jobs groups
  outbox_id event_snapshot_id indexed_snapshot_id feed_id trigger accepted not_modified deferred retry_wait blocked stale failed
  queue_checks claimed published indexed feeds_checked last_queue_check_at next_at`.split(/\s+/))
const privateData = /[a-f0-9]{40,}|\b[a-f0-9]{20}\b|habr\.com|article42|Пример|свежесть данных|post-content-body|afterlink_session|invalid-[abc]|invalid\.example|bad\.invalid|private-marker|afterlink-slice/i

function parseText(line) {
  const row = {}
  const pair = /([a-z_]+)=("(?:[^"\\]|\\.)*"|[^ ]+)(?: |$)/y
  while (pair.lastIndex < line.length) {
    const [, key, value] = pair.exec(line)
    row[key] = /^(?:"|true$|false$|\d+$)/.test(value) && key !== 'request_id' ? JSON.parse(value) : value
  }
  return row
}

let check = 'формат и приватность'
try {
  const lines = readFileSync(0, 'utf8').trimEnd().split('\n')
  if (text) {
    const first = lines.indexOf(`Afterlink: ${address}`)
    assert.ok(first >= 0 && !lines.slice(0, first).some(line => line.includes('command=serve')))
    lines.splice(first, 1)
  }
  const rows = lines.map(line => text ? parseText(line) : JSON.parse(line))
  const requests = new Set()
  for (const row of rows) {
    check = 'перечень полей'
    assert.ok(Object.keys(row).every(key => fields.has(key)))
    check = 'приватность'
    assert.doesNotMatch(JSON.stringify(row), privateData)
    check = 'общие поля'
    assert.equal(row.storage, storage)
    assert.match(row.command, /^(serve|worker)$/)
    assert.match(row.time, /^\d{4}-\d\d-\d\dT\d\d:\d\d:\d\d(?:\.\d+)?Z$/)
    assert.match(row.level, text ? /^(INFO|WARN)$/ : /^(DEBUG|INFO|WARN)$/)
    assert.ok(row.component && row.event && row.msg)
    if (row.event === 'http.request') {
      check = 'итог HTTP'
      assert.match(row.request_id, /^[0-9a-f]{24}$/)
      assert.ok(!requests.has(row.request_id))
      requests.add(row.request_id)
      assert.ok(row.command === 'serve' && row.component === 'web' && row.route && row.action && row.outcome)
      for (const key of pg ? ['duration_ms', 'bytes_written', 'wait_ms'] : ['duration_ms', 'bytes_written']) {
        assert.ok(Number.isInteger(row[key]) && row[key] >= 0)
      }
      if (row.surface === 'health') assert.notEqual(row.status, 200)
    }
  }
  function expect(event, attrs) {
    check = attrs.action || event
    const matches = rows.filter(row => row.event === event && Object.entries(attrs).every(([key, value]) => row[key] === value))
    // При повторном запуске остановленного worker Compose сохраняет его прежние строки.
    if (event === 'worker.ready') assert.ok(matches.length)
    else assert.equal(matches.length, 1)
    return matches[0]
  }
  const ready = expect('server.ready', { command: 'serve', component: 'server', level: 'INFO', worker: false, ui })
  assert.ok(ready.version && ready === rows.find(row => row.command === 'serve'))
  if (!text) assert.equal(ready.address, address)
  if (scenario === 'cleanup') assert.equal(ready.cleanups_resumed, 1)
  if (scenario !== 'add') {
    expect('worker.ready', { command: 'worker', component: 'worker', level: 'INFO', poll_feeds: pg, version: ready.version })
  }
  if (scenario === 'add' || scenario === 'rebuild') {
    const add = expect('http.request', { action: 'articles.add', surface: 'local_api', status: 200, outcome: 'added', added: 1, existing: 0, rejected: 0 })
    assert.ok(!('job_id' in add))
    if (pg) {
      expect('http.request', { action: 'catalog.view', surface: ui, level: 'DEBUG', status: 304 })
    } else {
      expect('http.request', { action: 'static.get', level: 'DEBUG', status: 200 })
      expect('http.request', { surface: 'health', level: 'WARN', reason: 'host', status: 400 })
      expect('http.request', { level: 'WARN', reason: 'csrf', status: 403 })
    }
  }
  check = 'номера из библиотеки'
  assert.equal(ids.length, { add: 0, upload: 2, rebuild: 4, feed: 1, cleanup: 0, text: 1 }[scenario])
  assert.ok(ids.every(value => /^[1-9]\d*$/.test(value) && Number.isSafeInteger(Number(value))))
  const [id, snapshot, uploaded, event] = ids.map(Number)
  if (scenario === 'upload' || scenario === 'rebuild') {
    const queue = { command: 'worker', component: 'queue', job_id: id }
    const post = { surface: ui, method: 'POST' }
    if (pg) {
      assert.notEqual(uploaded, snapshot)
      expect('http.request', { ...post, action: 'article.upload', status: 200, outcome: 'published', snapshot_id: uploaded })
      expect('http.request', { ...post, action: 'article.enqueue', status: 200, mode: 'rebuild', outcome: 'queued', job_id: id })
      expect('index.delivered', { command: 'worker', component: 'indexer', level: 'INFO', outbox_id: event, event_snapshot_id: snapshot, indexed_snapshot_id: snapshot })
    } else {
      expect('http.request', { ...post, action: 'article.upload', status: 303, outcome: 'queued', job_id: id })
    }
    const claim = expect('job.claimed', { ...queue, level: 'INFO', attempts_used: 0 })
    if (!pg) {
      assert.ok(Number.isSafeInteger(claim.batch_id) && claim.batch_id > 0)
      queue.batch_id = claim.batch_id
    }
    expect('job.stage', { ...queue, level: 'DEBUG', stage: 'load', source: 'local' })
    expect('job.finished', { ...queue, level: 'INFO', attempts_used: 0, outcome: 'published', stage: 'publish', snapshot_id: snapshot })
  }
  if (scenario === 'feed') {
    expect('feed.checked', { command: 'worker', component: 'feeds', level: 'WARN', trigger: 'automatic', feed_id: id, outcome: 'blocked', reason: 'unsafe' })
  }
  if (text || snapshot) {
    const read = expect('http.request', { action: 'article.read', surface: ui, route: 'GET /articles/{id}/read', status: 200, outcome: 'served', snapshot_id: text ? id : snapshot })
    assert.ok(read.bytes_written > 0)
  }
} catch {
  console.error(`Ошибка docker-backend-logs (${storage}, ${scenario}): ${check}`)
  process.exitCode = 1
}
