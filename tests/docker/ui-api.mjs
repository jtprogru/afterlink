// Только одноразовая библиотека pg-smoke.sh. Сверяем сессию из контейнера до записи с хоста.
import assert from 'node:assert/strict'
import { readFile } from 'node:fs/promises'

const origin = `http://127.0.0.1:${process.env.AFTERLINK_PORT}`
const api = `http://127.0.0.1:${process.env.AFTERLINK_API_PORT}`
const prefix = '/api/ui/v1'
const article = '/articles/a23f9f9bad78e2ac1d59ee8a98e38c532b4811b7a6df73296e6944621bb22a52'
async function request(path, status, options = {}) {
  const response = await fetch(new URL(path, origin), { redirect: 'error', signal: AbortSignal.timeout(30000), ...options })
  assert.equal(response.status, status, path)
  return response
}

const cookie = process.env.SMOKE_COOKIE
const bootstrap = await request(`${prefix}/bootstrap`, 200, { headers: { cookie } })
assert.equal(bootstrap.headers.get('cache-control'), 'no-store')
const { csrf, version, capabilities } = await bootstrap.json()
assert.equal(version, 1)
assert.equal(capabilities.deleteArticle, false)
assert.ok(csrf && csrf === process.env.SMOKE_TOKEN, 'Порт хоста не ведёт на одноразовый стенд')
await request(`${api}${prefix}/bootstrap`, 400)
await request(`${prefix}/unknown?probe=private-marker`, 404, { headers: { 'x-request-id': 'private-marker' } })
await request(`${article}/assets/missing`, 404)
await request('/static/ui.js', 404)
const shell = await request(`${article}/snapshots/1/read`, 200)
assert.match(shell.headers.get('content-security-policy'), /script-src 'self'/)
assert.equal(shell.headers.get('referrer-policy'), 'no-referrer')
assert.equal(shell.headers.get('x-content-type-options'), 'nosniff')
assert.equal(shell.headers.get('cache-control'), 'no-store')
assert.equal(await shell.text(), await (await request('/', 200)).text())

const headers = { cookie, origin, 'sec-fetch-site': 'same-origin', 'x-csrf-token': csrf }
const body = new URLSearchParams({ url: 'https://habr.com/ru/articles/42/' })
for (const invalid of [{ origin: api }, { 'sec-fetch-site': 'cross-site' }, { 'x-csrf-token': 'invalid' }]) {
  await request(`${prefix}/articles`, 403, { method: 'POST', headers: { ...headers, ...invalid }, body })
}
for (const browser of [{ origin }, { 'sec-fetch-site': 'same-origin' }]) {
  await request('/api/v1/articles', 403, { method: 'POST', headers: { ...browser, 'content-type': 'text/uri-list' }, body: body.get('url') })
}
const duplicate = await request('/api/v1/articles', 200, { method: 'POST', headers: { 'content-type': 'text/uri-list' }, body: body.get('url') })
assert.equal((await duplicate.json()).existing, 1)
await request(`${prefix}/articles`, 200, { method: 'POST', headers, body })

const catalog = await request(`${prefix}/catalog`, 200, { headers: { cookie } })
const etag = catalog.headers.get('etag')
assert.ok(etag)
await request(`${prefix}/catalog`, 304, { headers: { cookie, 'if-none-match': etag } })

const {data:card} = await (await request(prefix+article, 200, {headers:{cookie}})).json()
assert.equal(card.Current, null)
const raw = await readFile('tests/smoke/testdata/article42.html')
for (const size of [20 * 1024 ** 2 + 1, 20 * 1024 ** 2]) {
  const form = new FormData()
  form.set('snapshot_id','0')
  if(card.RequiresSeq) form.set('seq',card.Seq)
  form.set('file', new Blob([raw, Buffer.alloc(size - raw.length, ' ')], { type: 'text/html' }), 'article42.html')
  const response = await request(`${prefix}${article}/html`, size > 20 * 1024 ** 2 ? 413 : 200, { method: 'POST', headers, body: form })
  assert.match(response.headers.get('content-type'), /^application\/json/)
}
const { data: uploaded } = await (await request(prefix + article, 200, { headers: { cookie } })).json()
assert.ok(uploaded.CanRebuild && /^[1-9]\d*$/.test(uploaded.Current?.ID))
const snapshot = uploaded.Current.ID
for (const path of [`${article}/files/html`, `${article}/snapshots/${snapshot}/files/html`, `${prefix}${article}/files/html`]) {
  const response = await request(path, 200)
  assert.match(response.headers.get('content-disposition'), /^attachment/)
  assert.equal(response.headers.get('content-type'), 'application/octet-stream')
  assert.equal((await response.arrayBuffer()).byteLength, 20 * 1024 ** 2)
}
const rebuild = new URLSearchParams({ mode: 'rebuild', snapshot_id: snapshot })
if (uploaded.RequiresSeq) rebuild.set('seq', uploaded.Seq)
await request(`${prefix}${article}/jobs`, 200, { method: 'POST', headers, body: rebuild })
