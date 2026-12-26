<script setup lang="ts">
import { caps, href, time } from './ui'
import { classification, type CatalogItem, type CatalogSummary } from './catalog'
import ArticleList from './ArticleList.vue'

interface Dashboard extends CatalogSummary {
  Unavailable: number
  Percent: number
  Recent: CatalogItem[]
  Older: CatalogItem[]
  NextOld: string
  Suggestion: CatalogItem | null
  CanChange: boolean
  Groups: Record<string, { Name: string; Total: number; Readable: number }[]>
  Peak: Record<string, number>
}
defineProps<{ data: Dashboard }>()
const metrics = [
  ['total', 'В каталоге', '/catalog', 'library-big', 'orange', 'total'],
  ['readable', 'Можно читать локально', '/catalog?readable=1', 'circle-check', 'green', 'saved'],
  ['waiting', 'Ожидают', '/catalog?status=waiting', 'clock-3', 'blue', 'waiting'],
  ['attention', 'Нужны действия', '/catalog?attention=1', 'circle-alert', 'amber', 'errors'],
] as const
const archive = [
  ['saved', 'Сохранены', 'status=saved'], ['manual_html', 'Из браузера', 'manual_html=1'],
  ['html', 'Только HTML', 'status=html'], ['check', 'Проверить', 'status=check'], ['errors', 'Ошибки', 'status=errors'],
] as const
const rankings = { topic: 'Тематики', year: 'Публикации по годам' }
</script>

<template>
  <header class="heading">
    <h1>Обзор библиотеки</h1>
    <a v-if="caps.processing && data.Heartbeat" class="signal" href="/processing">
      <span class="badge" :class="data.Online ? 'green online' : 'amber'" :title="`Последний сигнал: ${time(data.Heartbeat)}`">
        {{ data.Online ? 'Обработчик активен' : 'Нет сигнала обработчика' }}
      </span>
    </a>
  </header>
  <div id="dashboard">
    <div v-if="data.Recent.length || data.Missing" id="metrics" class="metrics">
      <a v-for="[key, label, link, icon, tone, id] in metrics" :id="`metric-${id}`" :key="key" :href="link" class="metric panel" :class="tone">
        <span class="stat-icon"><Icon :name="icon" /></span>
        <div><span>{{ label }}</span><strong :id="`count-${id}`">{{ data.Counts[key] ?? 0 }}</strong></div>
        <Icon name="chevron-right" />
      </a>
    </div>
    <p v-if="data.Missing !== null && (data.Recent.length || data.Missing)" class="row dashboard-missing">
      <a class="btn plain" href="/catalog?missing=1"><Icon name="circle-alert" />Недоступны без копии: {{ data.Missing }}</a>
      <a class="btn plain" href="/catalog?unavailable=1"><Icon name="unlink" />Все недоступные оригиналы: {{ data.Unavailable }}</a>
    </p>
    <div class="dashboard">
      <div class="stack">
        <section id="recent" :class="data.Recent.length ? 'panel' : 'empty'">
          <template v-if="!data.Recent.length">
            <Icon name="inbox" />
            <h2>{{ data.Missing ? 'Все ссылки в разделе «Недоступны без копии».' : 'В каталоге пока нет статей.' }}</h2>
            <p v-if="caps.add">Добавьте ссылку<span v-if="caps.inbox"> или выберите её в разделе <a href="/inbox">«Найдено»</a></span>.</p>
            <p v-if="caps.processing">Нажмите «Обработать» в карточке, затем «Читать», чтобы открыть локальную копию.</p>
          </template>
          <div class="section">
            <h2 v-if="data.Recent.length">Недавно добавленные</h2>
            <a class="btn forward" href="/catalog"><Icon name="arrow-right" />Открыть каталог</a>
          </div>
          <ArticleList :items="data.Recent" summary />
        </section>
        <section v-if="data.Recent.length" id="archive" class="panel archive">
          <div class="section">
            <h2>Состояние архива</h2>
            <a v-if="caps.processing" class="btn plain" href="/processing"><Icon name="activity" />К обработке</a>
          </div>
          <a class="row" href="/catalog?readable=1"><strong>{{ data.Percent }}%</strong>Можно читать локально: {{ data.Counts.readable ?? 0 }} из {{ data.Counts.total }}</a>
          <meter class="track" min="0" max="100" :value="data.Percent" aria-label="Доля локальных копий" />
          <div class="pairs">
            <a v-for="[key, label, filter] in archive" :key="key" :href="`/catalog?${filter}`">{{ label }} <b>{{ data.Counts[key] ?? 0 }}</b></a>
            <a v-if="data.Missing === null" href="/catalog?unavailable=1">Оригинал недоступен <b>{{ data.Unavailable }}</b></a>
          </div>
          <p class="hint">Если оригинал недоступен, локальную копию всё равно можно читать.</p>
        </section>
        <section v-if="data.Older.length" id="discovery" class="panel">
          <div class="section">
            <h2>Из глубин архива</h2>
            <a v-if="data.NextOld" id="other-old" class="btn forward" :href="href({ older: data.NextOld, suggestion: data.Suggestion?.ID ?? null }, '/') + '#discovery'">
              <Icon name="arrow-right" />Показать другие
            </a>
          </div>
          <ArticleList :items="data.Older" summary />
        </section>
      </div>
      <div class="stack">
        <section id="suggestion" class="panel suggestion" :data-suggestion="data.Suggestion?.ID">
          <div class="section">
            <h2><Icon name="sparkles" />Что почитать?</h2>
            <a v-if="data.Suggestion && data.CanChange" id="another" class="btn" aria-label="Другая" title="Предложить другую статью"
              :href="href({ another: data.Suggestion.ID, older: data.Older[0]?.ID ?? null }, '/') + '#suggestion'"><Icon name="shuffle" /></a>
          </div>
          <template v-if="data.Suggestion">
            <div class="suggestion-copy">
              <h3><a class="title" :href="`/articles/${data.Suggestion.ID}`" :title="data.Suggestion.Title">{{ data.Suggestion.Title }}</a></h3>
              <Metadata :author="data.Suggestion.Author" :site="data.Suggestion.Site" :published="data.Suggestion.Published ?? undefined" />
              <p class="hint">{{ classification(data.Suggestion) }}</p>
            </div>
            <div class="row">
              <a class="btn primary" :href="`/articles/${data.Suggestion.ID}/read`"><Icon name="book-open" />Читать</a>
              <a class="btn forward" :href="`/collection?first=${data.Suggestion.ID}`"><Icon name="arrow-right" />Подборка</a>
            </div>
          </template>
          <p v-else>Пока нет статей для подборки.</p>
        </section>
        <template v-for="(label, key) in rankings" :key="key">
          <section v-if="data.Groups[key].length" :id="key === 'year' ? 'years' : 'topics'" class="panel ranking">
            <div class="section"><h2>{{ label }}</h2><span class="hint">Всего / локально</span></div>
            <div class="bars">
              <div v-for="group in data.Groups[key]" :key="group.Name" class="bar">
                <a :href="href({ [key]: group.Name }, '/catalog')">{{ group.Name }}</a>
                <meter class="track" min="0" :max="data.Peak[key]" :value="group.Total" :aria-label="group.Name" />
                <a :href="href({ [key]: group.Name }, '/catalog')" :aria-label="`${group.Name}: всего ${group.Total}`">{{ group.Total }}</a>
                <a :href="href({ [key]: group.Name, readable: 1 }, '/catalog')" :aria-label="`${group.Name}: локально ${group.Readable}`">{{ group.Readable }}</a>
              </div>
            </div>
            <a v-if="key === 'topic'" class="btn forward" href="/catalog#topic"><Icon name="arrow-right" />Все тематики</a>
          </section>
        </template>
      </div>
    </div>
  </div>
</template>
