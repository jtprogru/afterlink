<script setup lang="ts">
import { ref, useTemplateRef, watch } from 'vue'
import { caps, date, href, time, useView, type Paging } from './ui'

const states = { new: 'Новые', saved: 'В библиотеке', skipped: 'Пропущенные', all: 'Все' }
const reactions = { like: 'Нравится', dislike: 'Не нравится', none: 'Без отметки' }
const decisions = { new: 'Новая', skipped: 'Пропущено', saved: 'Сохранено' }
interface Subscription { ID: string; Name: string }
interface Observation { FirstSeen: number | null; LastSeen: number | null }
interface Finding extends Observation {
  ID: string
  Title: string
  Author: string
  Site: string
  Original: string
  Published: string | null
  ArticleID: string
  Decision: keyof typeof decisions
  Reaction: keyof typeof reactions
  Supported: boolean
  Local: boolean
  OriginRemoved: boolean
  Feeds: (Subscription & Observation)[]
}
const props = defineProps<{ data: {
  Items: Finding[]; Paging: Paging; Subscriptions: Subscription[]; Options: Paging
  Query: string; State: keyof typeof states; Sort: string; SubscriptionID: string
  Reactions: boolean; Reaction: keyof typeof reactions | ''
} }>()
const view = useView('inbox')
const query = ref(props.data.Query)
const sort = ref(props.data.Sort)
const state = ref(props.data.State)
const size = ref(props.data.Paging.Size)
const subscription = ref(props.data.SubscriptionID)
const reaction = ref(props.data.Reaction)
const options = useTemplateRef('options')
function resetFilters() {
  subscription.value = props.data.SubscriptionID
  reaction.value = props.data.Reaction
}
watch(() => props.data.Options.Page, () => options.value?.focus(), { flush: 'post' })
</script>

<template>
  <header class="heading">
    <h1>Найдено</h1>
    <a v-if="caps.sources || caps.directFeeds" class="btn outline" href="/sources"><Icon name="rss" />{{ caps.directFeeds ? 'Подписки' : 'Управлять источниками' }}</a>
  </header>
  <p class="lead">Публикации из лент. {{ data.Reactions ? 'Оценка не добавляет ссылку в библиотеку.' : '' }}</p>
  <div class="listing feed-list">
    <search class="row tools">
      <form class="row grow" method="get" action="/inbox" aria-label="Отбор публикаций">
        <div class="local grow">
          <Icon name="search" />
          <input type="search" name="q" aria-label="Название или автор" placeholder="Название или автор" maxlength="512" v-model="query" />
        </div>
        <input v-if="data.SubscriptionID" type="hidden" name="subscription_id" :value="data.SubscriptionID" />
        <input v-if="data.Reaction" type="hidden" name="reaction" :value="data.Reaction" />
        <input v-if="data.Options.Page > 1" type="hidden" name="subscriptions" :value="data.Options.Page" />
        <label class="field feed-state"><span class="sr">Состояние</span>
          <select name="state" v-model="state"><option v-for="(text, key) in states" :key="key" :value="key">{{ text }}</option></select>
        </label>
        <label class="field"><span class="sr">Порядок</span>
          <select name="sort" v-model="sort">
            <option value="seen">Сначала новые находки</option>
            <option value="published">По дате публикации</option>
            <option value="source">По подписке</option>
          </select>
        </label>
        <label class="field"><span class="sr">На странице</span>
          <select name="size" v-model="size"><option v-for="n in [10, 20, 25, 50]" :key="n" :value="n">По {{ n }}</option></select>
        </label>
        <button class="btn primary" type="submit"><Icon name="search" />Найти</button>
      </form>
      <Modal title="Фильтры" icon="sliders-horizontal" @open="resetFilters">
        <form class="feed-fields" method="get" action="/inbox" aria-label="Фильтры находок">
          <input type="hidden" name="q" :value="query" />
          <input type="hidden" name="state" :value="state" />
          <input type="hidden" name="sort" :value="sort" />
          <input type="hidden" name="size" :value="size" />
          <input v-if="data.Options.Page > 1" type="hidden" name="subscriptions" :value="data.Options.Page" />
          <label class="field">Подписка
            <select ref="options" name="subscription_id" v-model="subscription">
              <option value="">Все</option>
              <option v-if="subscription && !data.Subscriptions.some(s => s.ID === subscription)" :value="subscription" hidden>Подписка №{{ subscription }}</option>
              <option v-for="sub in data.Subscriptions" :key="sub.ID" :value="sub.ID">{{ sub.Name }} · №{{ sub.ID }}</option>
            </select>
          </label>
          <label v-if="data.Reactions" class="field">Отметка
            <select name="reaction" v-model="reaction">
              <option value="">Все</option>
              <option v-for="(label, value) in reactions" :key="value" :value="value">{{ label }}</option>
            </select>
          </label>
          <footer class="row"><a href="/inbox" class="btn"><Icon name="rotate-ccw" />Сбросить</a><button type="submit" class="btn primary"><Icon name="check" />Применить</button></footer>
        </form>
        <template v-if="data.Options.Page > 1 || data.Options.HasNext">
          <h3>Страницы списка подписок</h3>
          <Pager :page="data.Options" param="subscriptions" />
        </template>
      </Modal>
      <Views v-model="view" />
    </search>
    <div v-if="data.Query || data.SubscriptionID || data.Reaction || data.State !== 'new' || data.Sort !== 'seen'" class="applied row">
      <span v-if="data.Query" class="badge orange">{{ data.Query }}</span>
      <span v-if="data.SubscriptionID" class="badge orange">Подписка №{{ data.SubscriptionID }}</span>
      <span v-if="data.Reaction" class="badge orange">{{ reactions[data.Reaction] }}</span>
      <a class="btn" href="/inbox"><Icon name="rotate-ccw" />Сбросить</a>
    </div>
    <nav class="tabs" aria-label="Состояние публикации">
      <a v-for="(label, key) in states" :key="key" :href="href({ state: key, page: null })" :aria-current="data.State === key ? 'page' : undefined">{{ label }}</a>
    </nav>
    <div v-if="data.Items.length" class="items">
      <article v-for="item in data.Items" :key="item.ID" class="item" :aria-labelledby="`found-${item.ID}`">
        <span class="tile t1"><Icon name="rss" /></span>
        <div class="copy">
          <h2 class="title" :id="`found-${item.ID}`">{{ item.Title }}</h2>
          <Metadata :site="item.Site" :author="item.Author" :published="item.Published ?? undefined" />
          <div class="feed-origins hint" v-if="item.Feeds.length">Из лент:
            <ul><li v-for="sub in item.Feeds.slice(0, 2)" :key="sub.ID"><a :href="`/inbox?subscription_id=${sub.ID}&state=all`">{{ sub.Name }} · №{{ sub.ID }}</a></li></ul>
            <span v-if="item.Feeds.length > 2">Ещё {{ item.Feeds.length - 2 }} в подробностях</span>
          </div>
          <div v-else-if="item.OriginRemoved" class="hint">Удалённая подписка</div>
          <p v-if="data.Reactions && item.Reaction !== 'none'">Отметка: {{ reactions[item.Reaction] }}</p>
          <p v-if="!item.ArticleID && !item.Supported">Этот сайт пока не поддерживается.</p>
          <p v-else-if="!item.ArticleID && !caps.readOnly" class="hint">Сохранится только ссылка. Добавление не запускает загрузку.</p>
        </div>
        <span class="badge" :class="{ green: item.ArticleID, blue: !item.ArticleID && item.Decision === 'new' }">{{ item.ArticleID ? 'В библиотеке' : decisions[item.Decision] }}</span>
        <div class="actions row">
          <a v-if="item.Original" class="btn" :href="item.Original" target="_blank" rel="noopener noreferrer" aria-label="Оригинал" title="Оригинал"><Icon name="arrow-up-right" /></a>
          <form v-if="!caps.readOnly && caps.reactions && data.Reactions" class="row" method="post" :action="`/inbox/${item.ID}/reaction`" :aria-labelledby="`found-${item.ID}`">
            <input type="hidden" name="expected" :value="item.Reaction" />
            <button type="submit" class="btn" name="reaction" value="like" aria-label="Нравится" title="Нравится" :aria-pressed="item.Reaction === 'like'"><Icon name="thumbs-up" /></button>
            <button type="submit" class="btn" name="reaction" value="dislike" aria-label="Не нравится" title="Не нравится" :aria-pressed="item.Reaction === 'dislike'"><Icon name="thumbs-down" /></button>
            <button v-if="item.Reaction !== 'none'" type="submit" class="btn" name="reaction" value="none" aria-label="Снять отметку" title="Снять отметку"><Icon name="x" /></button>
          </form>
          <a v-if="item.ArticleID" class="btn" :href="`/articles/${item.ArticleID}`" aria-label="Карточка" title="Карточка" :aria-describedby="`found-${item.ID}`"><Icon name="file-text" /></a>
          <template v-else-if="!caps.readOnly && caps.inbox && caps.add">
            <form v-if="item.Supported" method="post" :action="`/inbox/${item.ID}/save`" :aria-labelledby="`found-${item.ID}`">
              <input type="hidden" name="decision" :value="item.Decision" />
              <button type="submit" class="btn" aria-label="В библиотеку" title="В библиотеку"><Icon name="bookmark-plus" /></button>
            </form>
            <form method="post" :action="`/inbox/${item.ID}/${item.Decision === 'skipped' ? 'restore' : 'skip'}`" :aria-labelledby="`found-${item.ID}`">
              <input type="hidden" name="decision" :value="item.Decision" />
              <button type="submit" class="btn" :aria-label="item.Decision === 'skipped' ? 'Вернуть' : 'Пропустить'" :title="item.Decision === 'skipped' ? 'Вернуть' : 'Пропустить'">
                <Icon :name="item.Decision === 'skipped' ? 'undo-2' : 'skip-forward'" />
              </button>
            </form>
          </template>
          <InfoPanel :title="`Находка №${item.ID}`" label="Подробности">
            <div class="feed-fields">
              <h3>{{ item.Title }}</h3>
              <dl>
                <dt>Автор</dt><dd>{{ item.Author || 'Нет данных' }}</dd>
                <dt>Сайт</dt><dd>{{ item.Site || 'Нет данных' }}</dd>
                <dt>Опубликовано</dt><dd>{{ date(item.Published) }}</dd>
                <dt>Решение</dt><dd>{{ decisions[item.Decision] }}</dd>
                <dt>В библиотеке</dt><dd>{{ item.ArticleID ? 'Да' : 'Нет' }}</dd>
                <dt>Локальная копия</dt><dd>{{ item.Local ? 'Есть' : 'Нет' }}</dd>
                <template v-if="data.Reactions"><dt>Отметка</dt><dd>{{ reactions[item.Reaction] }}</dd></template>
                <dt>Первое наблюдение</dt><dd>{{ time(item.FirstSeen) }}</dd>
                <dt>Последнее наблюдение</dt><dd>{{ time(item.LastSeen) }}</dd>
              </dl>
              <ul v-if="item.Feeds.length"><li v-for="sub in item.Feeds" :key="sub.ID">
                <a :href="`/inbox?subscription_id=${sub.ID}&state=all`">{{ sub.Name }} · №{{ sub.ID }}</a>
                <div>Первое наблюдение: {{ time(sub.FirstSeen) }} · Последнее наблюдение: {{ time(sub.LastSeen) }}</div>
              </li></ul>
              <p v-else-if="item.OriginRemoved">Удалённая подписка</p>
              <a v-if="item.Original" :href="item.Original" target="_blank" rel="noopener noreferrer"><Icon name="arrow-up-right" />Открыть оригинал</a>
            </div>
          </InfoPanel>
        </div>
      </article>
    </div>
    <section v-else class="empty">
      <h2>Публикаций не найдено</h2>
      <p v-if="caps.directFeeds">Для ранее подключённой ленты можно импортировать текущий выпуск в «Подписках».</p>
      <p v-else-if="caps.sources">Первый выпуск каждой подписки задаёт границу и не попадает в список.</p>
      <a class="btn" href="/inbox"><Icon name="rotate-ccw" />Сбросить фильтры</a>
    </section>
    <Pager :page="data.Paging" />
  </div>
</template>

<style scoped>
.actions, .actions form { gap: .25rem }
.actions { max-width: 24rem }
@container (max-width: 780px) {
  .item:has(.actions) { flex-wrap: wrap }
  .actions { grid-column: 1 / -1 }
}
</style>
