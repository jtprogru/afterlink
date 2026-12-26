<script setup lang="ts">
import { computed } from 'vue'
import { back, caps, date, href, refresh, time, useView, type Paging } from './ui'
import { htmlOrigin, type ArticleMeta, type ArticleVersion } from './article'

interface ArticleJob {
  ID: string
  BatchID: string
  State: string
  Label: string
  Operation: string
  Stage: string
  Attempts: number
  NextAt: number | null
  UpdatedAt: number | null
  Error: string
  Warning: string
  ResumeUpload: boolean
  Intermediate: boolean
}

interface Article {
  ID: string
  Seq: string
  RequiresSeq: boolean
  Meta: ArticleMeta
  Original: string
  Origin: string
  CreatedAt: number | null
  UpdatedAt: number | null
  CheckedAt: number | null
  UnavailableSince: number | null
  CheckError: string
  Status: string
  StatusLabel: string
  Changed: boolean
  MissingCopy: boolean
  BadHTML: boolean
  BadMD: boolean
  Latest: ArticleJob | null
  Busy: boolean
  Error: string
  SourceOnly: boolean
  RetryID: string
  RetryStage: string
  RetryError: string
  NoSignal: boolean
  Heartbeat: number | null
  UploadImmediate: boolean
  CanProcess: boolean
  CanRefresh: boolean
  CanRetry: boolean
  CanRebuild: boolean
  CanUpload: boolean
  CanDelete: boolean
  Subscriptions: { ID: string; Name: string }[]
  Current: ArticleVersion | null
  History: ArticleVersion[]
  Paging: Paging
}

const props = defineProps<{ data: Article }>()
const view = useView('versions')
const path = computed(() => `/articles/${props.data.ID}`)
const job = computed(() => props.data.Latest)
const snapshot = computed(() => props.data.Current?.ID ?? '0')
const versionPath = (id: string) => `${path.value}/snapshots/${id}`
const fields = computed(() => ({
  snapshot_id: snapshot.value,
  ...(props.data.RequiresSeq && { seq: props.data.Seq }),
}))
</script>

<template>
  <div id="article" class="article">
    <button type="button" class="btn back" @click="back('/catalog')"><Icon name="arrow-left" />Назад</button>
    <h1>{{ data.Meta.Title }}</h1>
    <Metadata :author="data.Meta.Author" :site="data.Meta.Site" :published="data.Meta.Published ?? undefined" />
    <p v-if="data.Changed" class="warning" role="alert">
      Редакция изменилась. Показана текущая версия.
      <a :href="path">Открыть текущую карточку</a> или <a href="#history">историю версий</a>.
    </p>
    <div class="row leadActions">
      <span v-if="data.MissingCopy" class="badge failed">Недоступна без копии</span>
      <span v-else class="badge" :class="data.Status">{{ data.StatusLabel }}<template v-if="data.Current"> · {{ htmlOrigin(data.Current.Origin) }}</template></span>
      <a v-if="data.Current && !data.BadHTML" class="btn primary" :href="`${path}/read?snapshot_id=${snapshot}`">
        <Icon name="book-open" />{{ data.Changed ? 'Читать текущую версию' : 'Читать' }}
      </a>
      <a class="btn outline" :href="data.Original" target="_blank" rel="noopener noreferrer"><Icon name="arrow-up-right" />Оригинал</a>
      <InfoPanel title="Ещё">
        <template #trigger><Icon name="ellipsis" /><span class="sr">Ещё</span></template>
        <div class="menu">
          <a v-if="caps.processing || job" class="btn" href="#processing-title"><Icon name="activity" />Обработка</a>
          <a class="btn" href="#files-title"><Icon name="download" />Локальные файлы</a>
          <a v-if="caps.processing && data.CanUpload" class="btn" href="#upload-html"><Icon name="upload" />Загрузить HTML из браузера</a>
          <a v-if="data.History.length" class="btn" href="#history"><Icon name="history" />История версий</a>
          <a v-if="caps.deleteArticle && data.CanDelete" class="btn danger" href="#delete-article"><Icon name="trash-2" />Удалить статью из библиотеки</a>
        </div>
      </InfoPanel>
    </div>
    <p v-if="data.MissingCopy" class="warning">Обработчик не получил статью. Ссылка сохранена отдельно.</p>
    <p v-if="data.CheckError" class="warning">
      {{ data.UnavailableSince ? 'Оригинал недоступен' : 'Не удалось проверить оригинал' }}: {{ data.CheckError }}.
      <template v-if="data.Current && !data.BadHTML">Сохранённая копия доступна.</template>
      <template v-if="data.UnavailableSince">Недоступен обработчику с {{ time(data.UnavailableSince) }}.</template>
    </p>
    <div class="columns">
      <section class="panel padded">
        <div v-if="caps.processing || job" class="job">
          <div class="section">
            <h2 id="processing-title" tabindex="-1">Обработка</h2>
            <span v-if="job" class="badge" :class="job.State">{{ job.Label }}</span>
          </div>
          <template v-if="job">
            <p>
              <a v-if="caps.processing" :href="`/processing#job-${job.ID}`">Задание №{{ job.ID }}</a>
              <template v-else>Задание №{{ job.ID }}</template> · {{ time(job.UpdatedAt) }}
              <a v-if="caps.processing && job.BatchID !== '0'" :href="`/processing#batch-${job.BatchID}`"> · К запуску</a>
            </p>
            <p>{{ job.Operation }}<template v-if="job.Stage"> · Этап: {{ job.Stage }}</template> · Попыток HTTP: {{ job.Attempts }} (HTML)</p>
            <p v-if="job.State === 'retry_wait'">Следующая попытка: {{ time(job.NextAt) }}</p>
            <p v-if="job.Intermediate">Сохранён промежуточный HTML для обработки.</p>
            <p v-if="job.Warning" class="hint">{{ job.Warning }}</p>
            <p v-if="job.Error && !data.SourceOnly && job.Error !== data.CheckError" class="warning">{{ job.Error }}</p>
            <p v-if="job.ResumeUpload" class="hint">Если передача прервалась, через пять минут отправьте тот же HTML ещё раз.</p>
          </template>
          <p v-else class="hint">Обработчик скачает статью и создаст локальные копии в HTML и Markdown.</p>
          <p v-if="data.Error && data.Error !== job?.Error && data.Error !== data.CheckError" class="warning">{{ data.Error }}</p>
          <p v-if="data.RetryError && data.RetryID !== job?.ID && data.RetryError !== data.Error" class="warning">Задание №{{ data.RetryID }}: {{ data.RetryError }}</p>
          <template v-if="caps.processing">
            <form v-if="data.CanRetry" method="post" :action="`${path}/jobs`" class="row" aria-label="Повтор задания">
              <input v-for="(value, key) in fields" :key="key" type="hidden" :name="key" :value="value">
              <input type="hidden" name="failed_job_id" :value="data.RetryID">
              <button type="submit" name="mode" value="retry" class="btn primary"><Icon name="rotate-ccw" />Повторить задание №{{ data.RetryID }} · {{ data.RetryStage }}</button>
            </form>
            <form v-if="data.CanProcess || data.CanRefresh || data.CanRebuild" method="post" :action="`${path}/jobs`" class="row" aria-labelledby="processing-title">
              <input v-for="(value, key) in fields" :key="key" type="hidden" :name="key" :value="value">
              <button v-if="data.CanProcess" type="submit" name="mode" value="process" class="btn primary"><Icon name="play" />Обработать</button>
              <template v-if="data.CanRebuild">
                <button type="submit" name="mode" value="images" class="btn outline"><Icon name="images" />Скачать изображения</button>
                <button type="submit" name="mode" value="rebuild" class="btn outline"><Icon name="file-pen" />Пересобрать Markdown</button>
              </template>
              <button v-if="data.CanRefresh" type="submit" name="mode" value="refresh" class="btn outline"><Icon name="refresh-cw" />Обновить с сайта</button>
            </form>
            <p v-if="data.NoSignal" class="hint">Нет сигнала от обработчика.<template v-if="data.Heartbeat"> Последний сигнал: {{ time(data.Heartbeat) }}.</template></p>
            <button v-if="data.Busy" class="btn" type="button" @click="refresh()"><Icon name="refresh-cw" />Проверить состояние</button>
          </template>
          <p v-else-if="data.Busy" class="hint">В режиме просмотра задания не выполняются.</p>
          <hr>
        </div>
        <h2 id="files-title" tabindex="-1">Локальные файлы</h2>
        <p v-if="data.Current">Версия №{{ snapshot }} · {{ time(data.Current.CreatedAt) }}</p>
        <div class="file row">
          <template v-if="data.BadHTML">HTML · Файл отсутствует или повреждён</template>
          <template v-else-if="data.Current">
            <a class="btn" :href="`/api/ui/v1${versionPath(snapshot)}/files/html`" download><Icon name="file-code" />Скачать HTML</a>
            <small>{{ data.Current.HTMLSize }} байт</small>
          </template>
          <template v-else>HTML <small>Нет файла</small></template>
        </div>
        <div class="file row">
          <template v-if="data.BadMD">Markdown · Файл отсутствует или повреждён</template>
          <template v-else-if="data.Current?.HasMD">
            <a class="btn" :href="`/api/ui/v1${versionPath(snapshot)}/files/md`" download><Icon name="file-down" />Скачать Markdown</a>
            <small>{{ data.Current.MDSize }} байт</small>
          </template>
          <template v-else>Markdown <small>Нет файла</small></template>
        </div>
        <p v-if="data.Current" class="hint">Вне Afterlink скачанные файлы могут обращаться в сеть.</p>
        <div v-if="caps.processing && data.CanUpload" id="upload-html" tabindex="-1" class="row">
          <Modal title="Загрузить HTML из браузера" icon="upload">
            <form method="post" :action="`${path}/html`" enctype="multipart/form-data" class="stack" aria-label="Загрузка HTML">
              <p id="upload-help" class="hint">Сохраните доступную вам страницу как «Только HTML» (UTF-8, до 20 МиБ). Она сохранится локально целиком и может содержать личные данные.
                {{ data.UploadImmediate ? 'HTML и Markdown сохранятся сразу, без обращения к сайту. Изображения можно загрузить отдельно.' : 'Обработчик может запросить изображения с сайта.' }}</p>
              <input v-for="(value, key) in fields" :key="key" type="hidden" :name="key" :value="value">
              <label class="field" for="html-file">HTML этой статьи (обязательно)
                <input id="html-file" type="file" name="file" accept=".html,.htm,text/html" required aria-describedby="upload-help" autofocus>
              </label>
              <footer class="row"><button type="submit" class="btn primary"><Icon name="upload" />Обновить из файла</button></footer>
            </form>
          </Modal>
        </div>
      </section>
      <section class="panel padded">
        <h2>О статье</h2>
        <dl class="facts">
          <dt>Автор</dt><dd>{{ data.Meta.Author || 'Нет данных' }}</dd>
          <dt>Сайт</dt><dd>{{ data.Meta.Site }}</dd>
          <dt>Публикация</dt><dd>{{ date(data.Meta.Published) }}</dd>
          <dt>Изменена на сайте</dt><dd>{{ time(data.Meta.ModifiedAt) }}</dd>
          <dt v-if="data.Meta.Topics.length">Темы</dt><dd v-if="data.Meta.Topics.length">{{ data.Meta.Topics.join(', ') }}</dd>
          <dt>Метки</dt><dd>{{ data.Meta.Types.join(' · ') || 'Нет меток' }}</dd>
          <dt>Сложность</dt><dd>{{ data.Meta.Complexity }}</dd>
          <dt>ID</dt><dd>{{ data.ID }}</dd>
          <dt>Способ добавления</dt><dd>{{ data.Origin === 'manual' ? 'Вручную' : 'Из найденных' }}</dd>
          <dt>Добавлена</dt><dd>{{ time(data.CreatedAt) }}</dd>
          <dt v-if="data.UpdatedAt">Запись обновлена</dt><dd v-if="data.UpdatedAt">{{ time(data.UpdatedAt) }}</dd>
          <dt>Оригинал</dt><dd>{{ !data.CheckedAt ? 'Проверки не было' : data.UnavailableSince ? 'Недоступен' : data.CheckError ? 'Не удалось проверить' : 'Доступен при проверке' }}
            <template v-if="data.CheckedAt"><br><small>{{ time(data.CheckedAt) }}</small></template>
          </dd>
        </dl>
        <div v-if="data.Subscriptions.length" class="feed-origins hint">Из лент:
          <ul><li v-for="sub in data.Subscriptions" :key="sub.ID"><a :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a></li></ul>
        </div>
      </section>
    </div>
    <section v-if="data.History.length" id="history" tabindex="-1" class="panel versions listing">
      <div class="section"><h2>История версий</h2><Views v-model="view" /></div>
      <nav class="row" aria-label="Число версий на странице">
        <span>На странице:</span>
        <a v-for="size in [10, 25, 50]" :key="size" class="btn" :class="{ picked: data.Paging.Size === size }" :aria-current="data.Paging.Size === size ? 'true' : undefined"
          :href="href({ size, page: null, snapshot: null }) + '#history'">{{ size }}</a>
      </nav>
      <ol class="items" role="list" :start="(data.Paging.Page - 1) * data.Paging.Size + 1">
        <li v-for="v in data.History" :key="v.ID" :id="`snapshot-${v.ID}`" class="item" tabindex="-1">
          <span class="tile t0"><Icon name="history" /></span>
          <div class="copy">
            <h3 class="title">Версия №{{ v.ID }}</h3>
            <div class="meta"><span>{{ time(v.CreatedAt) }}</span><span>{{ htmlOrigin(v.Origin) }}</span><span>{{ v.HasMD ? 'HTML и Markdown' : 'Только HTML' }}</span></div>
            <p v-if="v.Title">{{ v.Title }}</p>
          </div>
          <span v-if="v.ID === snapshot" class="badge green">Текущая</span>
          <div class="actions">
            <a class="btn" :href="`${versionPath(v.ID)}/read`" :aria-label="`Читать версию №${v.ID}`" title="Читать версию"><Icon name="book-open" /></a>
            <a class="btn" :href="`/api/ui/v1${versionPath(v.ID)}/files/html`" download :aria-label="`Скачать HTML версии №${v.ID}`" title="Скачать HTML"><Icon name="file-code" /></a>
            <a v-if="v.HasMD" class="btn" :href="`/api/ui/v1${versionPath(v.ID)}/files/md`" download :aria-label="`Скачать Markdown версии №${v.ID}`" title="Скачать Markdown"><Icon name="file-down" /></a>
          </div>
        </li>
      </ol>
      <Pager :page="data.Paging" />
    </section>
    <div v-if="caps.deleteArticle && data.CanDelete" id="delete-article" tabindex="-1">
      <Modal title="Удалить статью из библиотеки" icon="trash-2">
        <form method="post" :action="`${path}/delete`" class="stack" aria-label="Удаление статьи">
          <p id="delete-help" class="warning"><span><strong>{{ data.Meta.Title }}</strong><br>Будут удалены сама ссылка, все версии статьи, файлы, изображения, история заданий и связанная находка в «Найдено». Отменить удаление нельзя. На резервные копии оно не повлияет.</span></p>
          <input v-for="(value, key) in fields" :key="key" type="hidden" :name="key" :value="value">
          <input type="hidden" name="last_job_id" :value="job?.ID ?? '0'">
          <label class="check" for="confirm-delete"><input id="confirm-delete" type="checkbox" name="confirm" value="1" required aria-describedby="delete-help">Подтверждаю удаление без возможности отмены</label>
          <footer class="row"><button type="submit" class="btn destructive"><Icon name="trash-2" />Удалить статью навсегда</button></footer>
        </form>
      </Modal>
    </div>
  </div>
</template>
