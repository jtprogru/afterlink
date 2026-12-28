<script setup lang="ts">
import { computed } from 'vue'
import { caps, href, useView } from './ui'
import { currentStates, type FeedListData } from './feeds'

const props = defineProps<{ data: FeedListData; direct?: boolean }>()
const view = useView(props.direct ? 'direct_feeds' : 'sources')
const searchLabel = props.direct ? 'Название подписки' : 'Вопрос'
const archive = computed(() => props.data.State === 'retired')
const kind = computed(() => caps.directFeeds && caps.sources ? (props.direct ? 'direct' : 'section') : null)
const currentURL = computed(() => href({ kind: kind.value, size: props.data.Paging.Size }, '/sources'))
const archiveURL = computed(() => href({ state: 'retired' }, currentURL.value))
</script>

<template>
  <nav v-if="kind" class="tabs" aria-label="Виды подписок">
    <a href="/sources?kind=direct" :aria-current="direct ? 'page' : undefined"><Icon name="rss" />Прямые подписки</a>
    <a href="/sources?kind=section" :aria-current="!direct ? 'page' : undefined"><Icon name="globe" />Источники</a>
  </nav>
  <nav class="tabs" aria-label="Списки подписок">
    <a :href="currentURL" :aria-current="!archive ? 'page' : undefined"><Icon :name="direct ? 'rss' : 'globe'" />{{ direct ? 'Текущие' : 'Все источники' }}</a>
    <a :href="archiveURL" :aria-current="archive ? 'page' : undefined"><Icon name="archive" />Архив <span>{{ data.Archived }}</span></a>
  </nav>
  <p v-if="archive && direct" class="lead">Эти подписки больше не пополняют «Найдено». История находок сохранена. Для восстановления нужен прежний адрес ленты.</p>
  <p v-else-if="archive" class="lead">Здесь только отсоединённые подписки. Чтобы вернуть подписку, нажмите «Подключить ленту» и введите прежний адрес.</p>
  <p v-else-if="!direct" class="lead">Подписки на разделы сайта. Первый выпуск задаёт границу отбора.</p>
  <div class="listing feed-list">
    <search class="tools row">
      <form class="row grow" action="/sources" method="get" :aria-label="archive ? 'Поиск в архиве' : direct ? 'Отбор подписок' : 'Отбор источников'">
        <input v-if="kind" type="hidden" name="kind" :value="kind" />
        <div class="local grow">
          <Icon name="search" />
          <input type="search" name="q" :aria-label="searchLabel" :placeholder="searchLabel" maxlength="512" :value="data.Query" />
        </div>
        <input v-if="archive" type="hidden" name="state" value="retired" />
        <label v-else class="field"><span class="sr">Состояние</span>
          <select name="state" :value="data.State">
            <option value="">Все состояния</option>
            <option v-for="(text, key) in currentStates" :key="key" :value="key">{{ text }}</option>
          </select>
        </label>
        <label class="field"><span class="sr">На странице</span>
          <select name="size" :value="data.Paging.Size">
            <option v-for="size in [10, 25, 50]" :key="size" :value="size">По {{ size }}</option>
          </select>
        </label>
        <button class="btn primary" type="submit"><Icon name="check" />Применить</button>
        <a v-if="data.Query || (data.State && !archive)" :href="archive ? archiveURL : currentURL" class="btn"><Icon name="rotate-ccw" />Сбросить</a>
      </form>
      <Views v-model="view" />
    </search>
    <div v-if="data.Paging.Total" class="items"><slot /></div>
    <section v-else class="empty">
      <h2 v-if="archive">{{ data.Query ? 'В архиве ничего не найдено' : 'Архив пока пуст' }}</h2>
      <h2 v-else>{{ direct ? 'Подписок не найдено' : 'Источников не найдено' }}</h2>
      <a v-if="data.Query || (data.State && !archive)" :href="archive ? archiveURL : currentURL" class="btn outline"><Icon name="rotate-ccw" />Показать все</a>
    </section>
    <Pager :page="data.Paging" />
  </div>
</template>
