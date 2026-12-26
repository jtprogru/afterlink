<script setup lang="ts">
import { computed, ref, watch } from 'vue'
import { busy, caps, error, go, href, intervalSeconds, lastUpdate, refresh, submit, time, useView } from './ui'
import ProcessingActions from './ProcessingActions.vue'
import type { ProcessingData } from './processing'

const props = defineProps<{ data: ProcessingData }>()
const view = useView('processing')
const selected = ref<string[]>([])
const size = ref(props.data.Paging.Size)
watch(() => props.data.Paging.Size, value => { size.value = value })
const retryOpen = ref(props.data.RetryPaging.Page > 1)
watch(() => props.data.RetryPaging.Page, () => { retryOpen.value = true })
async function retry(event: SubmitEvent) {
  const status = await submit(event)
  if (status === 200 || status === 409) selected.value = []
  if (error.value) retryOpen.value = true
}

const limitedSites = computed(() => props.data.Limits.filter(l => l.Reason === 'rate_limit').map(l => l.Key).sort().join(', '))
const current = computed(() => props.data.History.find(batch => batch.ID === props.data.BatchID))
const filterLabel = computed(() => props.data.Filters.find(filter => filter.Value === props.data.Status)?.Label)
const historyURL = computed(() => href({
  page: props.data.Paging.Page, batch: null, job: null, jobs: null,
  limit: null, period: null, zone: null, cap: null,
}))
const batchURL = (id: string) => href({ batch: id }, historyURL.value)
</script>

<template>
  <a v-if="current" :id="`batch-${current.ID}`" class="btn back" :href="`${historyURL}#summary-${current.ID}`"><Icon name="arrow-left" />К истории обработки</a>
  <header class="heading">
    <h1 v-if="current">{{ current.Single ? `Подробности задания №${data.Jobs[0]?.ID}` : `Состав партии №${current.ID}` }}</h1>
    <h1 v-else>Обработка</h1>
    <ProcessingActions v-if="caps.processing" v-show="!current" :data="data" />
  </header>
  <div class="refresh row live">
    <span v-if="lastUpdate">Обновлено: {{ time(lastUpdate) }}</span>
    <label for="interval">Автообновление</label>
    <select id="interval" v-model.number="intervalSeconds">
      <option :value="5">5 с</option><option :value="15">15 с</option>
      <option :value="30">30 с</option><option :value="60">1 мин</option>
      <option :value="0">Выкл.</option>
    </select>
    <button id="sync" type="button" class="btn" aria-label="Обновить сейчас" title="Обновить сейчас" :disabled="busy" @click="refresh()"><Icon name="refresh-cw" /></button>
  </div>
  <section v-if="!current" id="activity" aria-label="Сводка заданий">
    <nav class="tabs quick-filters" aria-label="Фильтр по статусу" aria-live="polite">
      <a v-for="filter in data.Filters" :key="filter.Value" :aria-current="data.Status === filter.Value ? 'true' : undefined"
        :href="href({ status: filter.Value || null, page: null, batch: null, job: null, jobs: null })">
        {{ filter.Label }} <span>{{ filter.Count }}</span>
      </a>
    </nav>
    <div class="activity hint">
      <div v-for="a in data.Running" :key="a.ArticleID">Активная статья: <a :href="`/articles/${a.ArticleID}`">{{ a.Title }}</a></div>
      <div v-if="data.NextRetry">Ближайшая попытка: {{ time(data.NextRetry) }}.</div>
      <span class="sr" role="status">{{ limitedSites ? `HTTP 429: ${limitedSites}.` : 'Ограничений HTTP 429 нет.' }}</span>
      <template v-if="data.Limits.length">
        <div>Лимиты запросов:</div>
        <ul>
          <li v-for="limit in data.Limits" :key="limit.Key">
            <strong>{{ limit.Key }}</strong> — {{ limit.Reason === 'rate_limit' ? 'HTTP 429: сайт ограничил запросы' : 'интервал между запросами' }}
            до {{ time(limit.Until) }} (ещё {{ limit.Remaining }} с).
          </li>
        </ul>
      </template>
      <div v-else-if="data.Counts.queued || data.Counts.running || data.Counts.retry_wait">Ограничений HTTP нет.</div>
      <div><strong id="worker" role="status">{{ data.Worker }}</strong> <span v-if="data.Heartbeat">Последний сигнал: {{ time(data.Heartbeat) }}.</span></div>
    </div>
  </section>
  <div v-if="!current" id="retries">
    <p v-if="data.Preview.Missing" class="hint"><a href="/catalog?missing=1">Недоступны без копии: {{ data.Preview.Missing }}</a>. Повторить загрузку можно в карточке статьи.</p>
    <details v-if="caps.processing && (data.Retries.length || selected.length)" id="retry-selection" :open="retryOpen"
      @toggle="retryOpen = ($event.target as HTMLDetailsElement).open">
      <summary class="btn outline"><Icon name="rotate-ccw" />Повторить ошибки</summary>
      <div class="panel padded">
        <fieldset class="checks">
          <legend>Выберите статьи из неудачных запусков.</legend>
          <label v-for="a in data.Retries" :key="a.FailedJobID" class="check" :for="`retry-${a.FailedJobID}`">
            <input :id="`retry-${a.FailedJobID}`" v-model="selected" type="checkbox" :value="`${a.ArticleID}:${a.FailedJobID}`">
            {{ a.Title }} · задание №{{ a.FailedJobID }}
          </label>
        </fieldset>
        <Pager :page="data.RetryPaging" param="retries" />
        <form class="row" method="post" action="/processing/batches" aria-label="Повтор выбранных заданий" @submit.stop="retry">
          <input type="hidden" name="mode" value="retry">
          <input v-for="value in selected" :key="value" type="hidden" name="retry" :value="value">
          <span role="status">Выбрано: {{ selected.length }} (на всех страницах)</span>
          <button type="button" class="btn" :disabled="!selected.length || busy" @click="selected = []"><Icon name="x" />Снять выбор</button>
          <button id="retry" type="submit" class="btn primary" :disabled="!selected.length || busy"><Icon name="rotate-ccw" />Повторить ошибки</button>
        </form>
      </div>
    </details>
  </div>
  <section class="listing" :aria-labelledby="current ? `batch-title-${current.ID}` : 'history-title'">
    <div v-if="!current" class="tools row">
      <h2 id="history-title" class="grow"><Icon name="activity" /> История обработки</h2>
      <form class="row" method="get" action="/processing" aria-label="Размер страниц обработки"
        @submit.prevent.stop="go(href({ size, page: null, jobs: null, job: null, batch: null, retries: null, runs: null }))">
        <label for="size">На странице</label>
        <select id="size" v-model.number="size" name="size"><option v-for="n in [10, 25, 50]" :key="n" :value="n">{{ n }}</option></select>
        <button type="submit" class="btn outline" aria-label="Применить размер страницы"><Icon name="check" /></button>
      </form>
      <Views v-model="view" />
    </div>
    <div :id="current ? 'batch-detail' : 'batches'">
      <div v-if="data.History.length" class="items">
        <article v-for="batch in current ? [current] : data.History" :id="current ? undefined : `batch-${batch.ID}`" :key="batch.ID" class="item batch" :class="batch.State">
          <span class="tile" :class="batch.Single ? 't0' : 't2'"><Icon :name="batch.Single ? 'file-cog' : 'layers'" /></span>
          <component :is="current ? 'div' : 'a'" class="copy" :id="`summary-${batch.ID}`" :href="current ? undefined : batchURL(batch.ID)">
            <span :id="`batch-title-${batch.ID}`" class="title clickable"><Icon v-if="!current" name="info" />{{ batch.Single?.Title ?? `Партия №${batch.ID}` }}</span>
            <span class="meta">
              <span v-if="batch.Operation">{{ batch.Operation }}</span><span>{{ batch.Kind }}</span>
              <span>{{ time(batch.CreatedAt) }}</span><span>Всего: {{ batch.Total }}</span>
            </span>
            <span class="meta job-meta"><span>Выполнено: {{ batch.Succeeded }}</span><span>Ошибок: {{ batch.Failed }}</span><span>Отменено: {{ batch.Cancelled }}</span></span>
            <progress :value="batch.Finished" :max="batch.Total" :aria-labelledby="`batch-title-${batch.ID}`"></progress>
          </component>
          <span class="badge" :class="batch.Tone">{{ batch.Result }}</span>
          <div class="actions">
            <template v-if="caps.processing && batch.CanControl">
              <form method="post" :action="`/processing/batches/${batch.ID}/${batch.State === 'active' ? 'pause' : 'resume'}`">
                <button type="submit" class="btn" :id="`control-${batch.ID}`" :disabled="busy" :aria-describedby="`batch-title-${batch.ID}`"
                  :title="batch.State === 'active' ? 'Пауза' : 'Продолжить'" :aria-label="batch.State === 'active' ? 'Пауза' : 'Продолжить'">
                  <Icon :name="batch.State === 'active' ? 'pause' : 'play'" />
                </button>
              </form>
              <form method="post" :action="`/processing/batches/${batch.ID}/stop`">
                <button type="submit" class="btn" :disabled="busy" aria-label="Остановить" title="Остановить" :aria-describedby="`batch-title-${batch.ID}`"><Icon name="square" /></button>
              </form>
            </template>
            <a v-else-if="batch.Single" class="btn" :href="`/articles/${batch.Single.ArticleID}`" aria-label="Карточка статьи" title="Карточка статьи" :aria-describedby="`batch-title-${batch.ID}`"><Icon name="file-text" /></a>
          </div>
        </article>
      </div>
      <div v-else class="empty"><Icon name="inbox" /><p>{{ data.Status ? 'Нет заданий с таким статусом.' : 'Запусков ещё нет.' }}</p></div>
      <template v-if="current">
        <p v-if="data.Status && !current.Single" class="hint">Фильтр «{{ filterLabel }}»: {{ data.JobPaging.Total }} из {{ current.Total }}. Итоги и действия относятся ко всей партии.</p>
        <Pager :page="data.JobPaging" param="jobs" :base="batchURL(current.ID)" />
        <ul class="job-list" role="list">
          <li v-for="job in data.Jobs" :key="job.ID">
            <div class="row">
              <a :id="`job-${job.ID}`" :href="`/articles/${job.ArticleID}`">{{ job.Title }}</a>
              <small>Задание №{{ job.ID }}</small><span class="badge" :class="job.State">{{ job.Status }}</span>
            </div>
            <div class="job-meta row hint">
              <span>{{ job.Operation }}</span><span>{{ time(job.UpdatedAt) }}</span>
              <span v-if="job.Stage && ['running', 'failed', 'retry_wait'].includes(job.State)">{{ job.Stage }}</span>
              <span>Попыток HTTP: {{ job.Attempts }}</span>
              <span v-if="job.State === 'retry_wait'">Повтор: {{ time(job.NextAt) }}</span>
            </div>
            <div v-if="job.Error" class="job-note" :class="job.State">{{ job.Error }}</div>
            <div v-if="job.Warning" class="job-note">Предупреждение: {{ job.Warning }}</div>
          </li>
        </ul>
        <Pager :page="data.JobPaging" param="jobs" :base="batchURL(current.ID)" />
      </template>
      <Pager v-else :page="data.Paging" :base="href({ batch: null, job: null, jobs: null })" />
    </div>
  </section>
  <section v-if="!current && data.Runs.length" id="runs" aria-labelledby="runs-title">
    <h2 id="runs-title">Журнал запусков</h2>
    <ul class="panel runs" role="list">
      <li v-for="run in data.Runs" :key="`${run.RunAt}-${run.ScheduledAt}-${run.Batch?.ID}`">
        {{ time(run.RunAt) }} (план: {{ time(run.ScheduledAt) }}) · {{ run.Reason }}
        <template v-if="run.Batch">
          · <a :href="href({ status: null }, batchURL(run.Batch.ID))">Партия №{{ run.Batch.ID }}</a>
          · Поступления: {{ run.FirstSeq }}–{{ run.LastSeq }}
          · Выполнено: {{ run.Batch.Succeeded }} · Ошибок: {{ run.Batch.Failed }} · Отменено: {{ run.Batch.Cancelled }}
        </template>
      </li>
    </ul>
    <Pager :page="data.RunPaging" param="runs" />
  </section>
</template>

<style scoped>
#size { width: auto; }
#retry-selection .panel { margin-block-start: 12px; }
#retry-selection .check { min-block-size: 24px; }
#batches .batch:not(.active, .paused) :is(.job-meta, progress),
.listing:has([value="compact"]:checked) progress { display: none; }
a.copy:focus-visible .title { white-space: normal; color: var(--accent); }
@media (pointer: coarse) {
  #retry-selection .check, a.copy { min-block-size: 44px; }
}
</style>
