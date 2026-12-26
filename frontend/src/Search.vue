<script setup lang="ts">
import { computed, ref } from 'vue'
import { href, time, useView, type Paging } from './ui'

interface Subscription { ID: string; Name: string }
interface Hit {
  ID: string
  SnapshotID: string
  Title: string
  Author: string
  Site: string
  Published: string | null
  Original: string
  Origins: string
  Subscriptions: Subscription[]
  Section: string
  BlockNo: number | null
  Excerpt: { Text: string; Mark: boolean }[]
}
interface SearchData {
  Query: { Q: string; Site: string; Author: string; SubscriptionID: string; PublishedFrom: string; PublishedTo: string }
  Sites: string[]
  Subscriptions: Subscription[]
  Paging: Paging
  Generation: string
  Version: string
  Documents: number
  Completed: number | null
  Verified: number
  CheckedTotal: number
  Invalid: boolean
  Missing: boolean
  Empty: boolean
  Changed: boolean
  Partial: boolean
  Incomplete: boolean
  Hits: Hit[]
}

const props = defineProps<{ data: SearchData }>()
const view = useView('search')
const q = ref(props.data.Query.Q)
const filters = computed(() => {
  const { Query, Paging } = props.data
  return { site: Query.Site, author: Query.Author, subscription_id: Query.SubscriptionID,
    published_from: Query.PublishedFrom, published_to: Query.PublishedTo, size: Paging.Size }
})
const card = (hit: Hit) => `/articles/${hit.ID}?snapshot_id=${hit.SnapshotID}`
const examples = ['Kubernetes', 'Linux', '"бюджет ошибок"']
</script>

<template>
  <header class="heading">
    <h1 id="search-title">Поиск по тексту</h1>
    <a class="btn outline" href="/catalog"><Icon name="library-big" />По названию и автору</a>
  </header>
  <div class="lead">
    <p>Поиск по текущим локальным копиям с Markdown. Ссылки и находки без текста сюда не попадают.</p>
    <p v-if="!data.Invalid && !data.Missing" class="hint">
      В индексе документов: {{ data.Documents }}.
      <template v-if="data.Completed">Последний полный проход: {{ time(data.Completed) }}. Проверено {{ data.Verified }} из {{ data.CheckedTotal }}.</template>
    </p>
  </div>
  <section class="listing" aria-label="Поиск по локальным копиям">
    <p v-if="data.Invalid" class="warning" id="search-error">Укажите до 16 слов или фраз и до 512 символов. Закройте кавычки и проверьте фильтры и порядок дат.</p>
    <div class="tools row">
      <div id="filters" class="row grow">
        <form class="local grow" action="/search" method="get" role="search" aria-labelledby="search-title">
          <Icon name="search" />
          <label for="q" class="sr">Слова или фраза</label>
          <input id="q" type="search" name="q" v-model="q" placeholder="Слова или фраза в кавычках"
            :aria-describedby="data.Invalid ? 'search-error search-help' : 'search-help'"
            autocorrect="off" autocapitalize="none" spellcheck="false" enterkeyhint="search">
          <input v-for="(value, key) in filters" :key="key" type="hidden" :name="key" :value="value">
          <button type="submit" class="btn" aria-label="Найти" title="Найти"><Icon name="arrow-right" /></button>
        </form>
        <Modal title="Фильтры">
          <template #trigger><Icon name="sliders-horizontal" />Фильтры</template>
          <form id="filters-more" action="/search" method="get" aria-label="Фильтры поиска">
            <input type="hidden" name="q" :value="q">
            <div class="fields">
              <label class="field" for="site">Сайт
                <select id="site" name="site" :value="filters.site" autofocus>
                  <option value="">Все сайты</option>
                  <option v-for="site in data.Sites" :key="site" :value="site">{{ site }}</option>
                </select>
              </label>
              <label class="field" for="author">Автор<input id="author" name="author" :value="filters.author" placeholder="Полное имя"></label>
              <label class="field" for="published_from">Опубликовано с<input type="date" id="published_from" name="published_from" :value="filters.published_from"></label>
              <label class="field" for="published_to">По день включительно<input type="date" id="published_to" name="published_to" :value="filters.published_to"></label>
              <label class="field" for="subscription_id">Подписка
                <select id="subscription_id" name="subscription_id" :value="filters.subscription_id">
                  <option value="">Все подписки и ручные добавления</option>
                  <option v-for="sub in data.Subscriptions" :key="sub.ID" :value="sub.ID">{{ sub.Name }} · №{{ sub.ID }}</option>
                </select>
              </label>
              <label class="field" for="size">На странице
                <select id="size" name="size" :value="filters.size"><option>10</option><option>25</option><option>50</option></select>
              </label>
            </div>
            <footer class="row">
              <a class="btn" href="/search"><Icon name="rotate-ccw" />Сбросить</a>
              <button type="submit" class="btn primary"><Icon name="check" />Применить</button>
            </footer>
          </form>
        </Modal>
        <a v-if="data.Invalid || data.Paging.Size !== 25 || Object.values(data.Query).some(Boolean)" class="btn" href="/search"><Icon name="rotate-ccw" />Сбросить</a>
      </div>
      <Views v-model="view" />
    </div>
    <p class="hint" id="search-help">Все слова должны встретиться в одной статье. Для точной фразы используйте прямые кавычки: <samp>"свежесть данных"</samp>. Обозначения вроде <samp>CI/CD</samp> ищутся со знаками. Запрос и фильтры могут остаться в истории браузера.</p>
    <p v-if="data.Missing" class="warning" role="status">Индекс ещё не построен. Пока можно искать <a href="/catalog">по названию и автору</a>.</p>
    <p v-else-if="data.Changed" class="warning">
      <a class="btn outline" :href="href({ page: null, generation: null })"><Icon name="refresh-cw" />Повторить поиск с первой страницы</a>
    </p>
    <template v-else-if="!data.Invalid">
      <p v-if="data.Partial" role="alert">Индекс отстаёт или часть текстов пропущена. Результаты могут быть неполными.</p>
      <p v-if="data.Incomplete" role="alert">Проверка не завершена. Уточните запрос, чтобы сократить число совпадений.</p>
      <p v-if="!data.Documents && !data.Incomplete" class="empty">В индексе пока нет пригодных текстов.</p>
      <div v-else-if="data.Empty" class="empty">
        <Icon name="text-search" /><h2>Поиск по локальным копиям</h2>
        <p>Введите слова или фразу для поиска.</p>
        <div class="row">
          <a v-for="sample in examples" :key="sample" class="btn outline"
            :href="href({ q: sample, page: null, generation: null })"><Icon name="search" />{{ sample }}</a>
        </div>
      </div>
      <template v-else>
        <p v-if="!data.Hits.length && !data.Incomplete && !data.Partial" class="empty" role="status">Подтверждённых совпадений на этой странице нет.</p>
        <div v-if="data.Hits.length" id="search-results" class="items">
          <article v-for="hit in data.Hits" :key="hit.ID" class="item" :aria-labelledby="`hit-${hit.ID}`">
            <span class="tile t2"><Icon name="text-search" /></span>
            <div class="copy">
              <h2 :id="`hit-${hit.ID}`"><a class="title" :href="card(hit)">{{ hit.Title }}</a></h2>
              <component :is="view === 'compact' ? 'details' : 'div'" class="match">
                <summary v-if="view === 'compact'">Подробности совпадения</summary>
                <Metadata :author="hit.Author" :site="hit.Site" :published="hit.Published ?? undefined" />
                <div class="hint">Версия {{ hit.SnapshotID }}</div>
                <div v-if="hit.Subscriptions.length" class="feed-origins hint">Из лент:
                  <ul><li v-for="sub in hit.Subscriptions.slice(0, 2)" :key="sub.ID"><a :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a></li></ul>
                  <details v-if="hit.Subscriptions.length > 2">
                    <summary>Ещё {{ hit.Subscriptions.length - 2 }}</summary>
                    <ul><li v-for="sub in hit.Subscriptions.slice(2)" :key="sub.ID"><a :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a></li></ul>
                  </details>
                </div>
                <p v-else-if="hit.Origins" class="hint">Подписки: {{ hit.Origins }}</p>
                <template v-if="hit.BlockNo">
                  <h3 v-if="hit.Section">{{ hit.Section }}</h3>
                  <p><template v-for="(segment, i) in hit.Excerpt" :key="i"><mark v-if="segment.Mark">{{ segment.Text }}</mark><template v-else>{{ segment.Text }}</template></template></p>
                </template>
                <p v-else>Совпадение только в названии</p>
              </component>
            </div>
            <div class="actions">
              <a v-if="hit.Original" class="btn" :href="hit.Original" target="_blank" rel="noopener noreferrer" :aria-describedby="`hit-${hit.ID}`"
                aria-label="Оригинал" title="Оригинал"><Icon name="arrow-up-right" /></a>
              <a v-if="hit.BlockNo" class="btn" :href="`/search/${hit.ID}/${hit.SnapshotID}/blocks/${hit.BlockNo}?version=${data.Version}`"
                aria-label="Проверить фрагмент" title="Проверить фрагмент" :aria-describedby="`hit-${hit.ID}`"><Icon name="text-search" /></a>
              <a class="btn" :href="`/articles/${hit.ID}/read?snapshot_id=${hit.SnapshotID}`" :aria-describedby="`hit-${hit.ID}`"
                aria-label="Читать локально" title="Читать локально"><Icon name="book-open" /></a>
              <a class="btn" :href="card(hit)" :aria-describedby="`hit-${hit.ID}`" aria-label="Карточка" title="Карточка"><Icon name="file-text" /></a>
            </div>
          </article>
        </div>
        <Pager :page="data.Paging" :generation="data.Generation" />
      </template>
    </template>
  </section>
</template>

<style scoped>
#search-results .match[open] :deep(.meta) { display: flex; }
#search-results .item .copy .match[open] :is(p, h3, .feed-origins) { display: block; }
</style>
