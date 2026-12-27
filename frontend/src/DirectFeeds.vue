<script setup lang="ts">
import { caps, go, route } from './ui'
import type { FeedListData, DirectFeed } from './feeds'
import FeedAddress from './FeedAddress.vue'
import FeedDeletion from './FeedDeletion.vue'
import FeedDirectForm from './FeedDirectForm.vue'
import FeedList from './FeedList.vue'
import FeedSubscription from './FeedSubscription.vue'

defineProps<{ data: FeedListData & { Feeds: DirectFeed[]; Candidates: string[] } }>()
</script>

<template>
  <header class="heading">
    <h1>{{ data.State === 'retired' ? 'Архив подписок' : 'Подписки' }}</h1>
    <div class="row">
      <a v-if="caps.inbox" href="/inbox" class="btn"><Icon name="inbox" />Найдено</a>
      <template v-if="caps.directFeeds && !caps.readOnly && data.State !== 'retired' && !data.Candidates.length">
        <Modal title="Поиск ленты по адресу блога" label="Найти ленту" icon="search">
          <form action="/sources/discover" method="post" class="feed-fields">
            <FeedAddress blog />
            <p class="hint">Укажите публичную страницу без параметров, например https://example.org/blog/*. Поиск запросит только эту страницу без /*. Подписка не создаётся.</p>
            <button type="submit" class="btn primary"><Icon name="search" />Найти ленту</button>
          </form>
        </Modal>
        <Modal title="Новая подписка" icon="plus" primary><FeedDirectForm /></Modal>
      </template>
    </div>
  </header>
  <section v-if="data.Candidates.length && caps.directFeeds && !caps.readOnly" class="panel padded stack">
    <h2>Новая подписка</h2>
    <FeedDirectForm :candidates="data.Candidates" />
    <button type="button" class="btn" @click="go(route, true)"><Icon name="x" />Отменить выбор</button>
  </section>
  <template v-else>
    <FeedList :data="data" direct>
      <article v-for="feed in data.Feeds" :key="feed.ID" class="item" :aria-labelledby="`feed-${feed.ID}`">
        <span class="tile t1"><Icon :name="feed.State === 'retired' ? 'archive' : 'rss'" /></span>
        <div class="copy">
          <h2 class="title" :id="`feed-${feed.ID}`">{{ feed.Name || feed.Host }} · №{{ feed.ID }}</h2>
          <FeedSubscription :feed="feed">
            <Modal :title="`Изменить подписку №${feed.ID}`" label="Изменить" icon="pencil"><FeedDirectForm :feed="feed" action="edit" /></Modal>
            <Modal v-if="feed.State === 'retired'" :title="`Восстановить подписку №${feed.ID}`" label="Восстановить" icon="undo-2">
              <FeedDirectForm :feed="feed" action="restore" />
            </Modal>
            <template v-else-if="!feed.URLMask">
              <Modal :title="`Заменить адрес подписки №${feed.ID}`" label="Заменить адрес" icon="replace"><FeedDirectForm :feed="feed" action="replace" /></Modal>
              <Modal v-if="feed.State === 'active' && !feed.Blocked" :title="`Импорт текущего выпуска №${feed.ID}`" label="Импортировать текущий выпуск" icon="import">
                <form method="post" :action="`/feeds/${feed.ID}/import`" class="feed-fields">
                  <input type="hidden" name="revision" :value="feed.Revision" />
                  <p>В «Найдено» попадут недостающие ссылки из текущего выпуска, включая ссылки на удалённые статьи. Дублей не будет, решения и отметки сохранятся.</p>
                  <label class="check"><input type="checkbox" required name="confirm" value="1" />Запросить весь текущий выпуск</label>
                  <button type="submit" class="btn primary"><Icon name="import" />Импортировать текущий выпуск</button>
                </form>
              </Modal>
            </template>
            <Modal v-if="data.State === 'retired' && feed.State === 'retired' && caps.deleteFeed"
              :title="`Удаление подписки №${feed.ID}`" label="Удалить навсегда" icon="trash-2">
              <FeedDeletion :id="feed.ID" />
            </Modal>
          </FeedSubscription>
          <FeedDirectForm v-if="feed.URLMask && feed.State !== 'retired' && caps.directFeeds && !caps.readOnly" :feed="feed" action="replace" />
        </div>
      </article>
    </FeedList>
    <p v-if="data.State !== 'retired'" class="hint feed-note">Ручная проверка не отменяет ограничения HTTP и сроки повторов.</p>
  </template>
</template>
