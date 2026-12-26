<script setup lang="ts">
import { caps } from './ui'
import type { FeedListData, SourceRule } from './feeds'
import FeedList from './FeedList.vue'
import FeedSourceForm from './FeedSourceForm.vue'
import FeedSubscription from './FeedSubscription.vue'

defineProps<{ data: FeedListData & { Rules: SourceRule[] } }>()
</script>

<template>
  <header class="heading">
    <h1>{{ data.State === 'retired' ? 'Архив подписок' : 'Источники' }}</h1>
    <div class="row">
      <a v-if="caps.inbox" class="btn" href="/inbox"><Icon name="inbox" />Найдено</a>
      <Modal v-if="caps.sources && !caps.readOnly && data.State !== 'retired'" title="Добавить источник" icon="plus" primary><FeedSourceForm /></Modal>
    </div>
  </header>
  <FeedList :data="data">
    <article v-for="rule in data.Rules" :key="rule.ID" class="item" :aria-labelledby="`source-${rule.ID}`">
      <span class="tile t1"><Icon name="globe" /></span>
      <div class="copy">
        <h2 class="title" :id="`source-${rule.ID}`">{{ rule.Name }}</h2>
        <div class="meta"><span>{{ rule.Host }}{{ rule.PathPrefix }}</span><span v-if="rule.Question">{{ rule.Question }}</span></div>
        <div class="row">
          <Modal :title="`Источник №${rule.ID}`" label="Об источнике" icon="info">
            <div class="feed-fields">
              <h3>{{ rule.Name }}</h3>
              <p>Область: {{ rule.Host }}{{ rule.PathPrefix }}</p>
              <p v-if="rule.Question">{{ rule.Question }}</p>
              <a v-if="rule.HomeURL" class="btn outline" :href="rule.HomeURL" target="_blank" rel="noopener noreferrer"><Icon name="arrow-up-right" />Домашняя страница</a>
            </div>
          </Modal>
          <template v-if="caps.sources && !caps.readOnly">
            <Modal :title="`Изменить источник №${rule.ID}`" label="Изменить источник" icon="pencil"><FeedSourceForm :rule="rule" /></Modal>
            <Modal :title="`Подключить ленту к источнику №${rule.ID}`" label="Подключить ленту" icon="rss"><FeedSourceForm :rule="rule" attach /></Modal>
          </template>
        </div>
        <FeedSubscription v-for="feed in rule.Subscriptions" :key="feed.ID" :feed="feed" />
        <div v-if="!rule.Subscriptions.length" class="hint">Только ручной поиск</div>
        <Pager v-else-if="rule.Paging.HasNext || rule.Paging.Page > 1" :page="rule.Paging" :param="`bindings_${rule.ID}`" />
      </div>
    </article>
  </FeedList>
</template>
