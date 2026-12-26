<script setup lang="ts">
import { caps, date } from './ui'
import { classification, type CatalogItem } from './catalog'

defineProps<{ items: CatalogItem[]; summary?: boolean; requiresSeq?: boolean }>()
</script>

<template>
  <div :class="{ 'items catalog': !summary }">
    <article v-for="item in items" :key="item.ID" :class="summary ? 'recent' : 'item'"
      :aria-labelledby="summary ? undefined : `article-${item.ID}`">
      <span v-if="summary && item.Attention" class="tile t4"><Icon name="circle-alert" /></span>
      <span v-else class="tile t0"><Icon :name="item.FromInbox ? 'rss' : 'file-text'" /></span>
      <div :class="summary ? 'grow' : 'copy'">
        <component :is="summary ? 'h3' : 'h2'">
          <a class="title" :title="summary ? item.Title : undefined" :id="summary ? undefined : `article-${item.ID}`" :href="`/articles/${item.ID}`">{{ item.Title }}</a>
        </component>
        <div v-if="summary" class="meta">
          <span v-if="item.Attention" class="attention">Нужны действия</span>
          <span>{{ item.Author || item.Site }}</span><span v-if="item.Topics.length">{{ item.Topics[0] }}</span>
          <span v-if="item.Published"><time>{{ date(item.Published) }}</time></span>
        </div>
        <template v-else>
          <Metadata :author="item.Author" :site="item.Site" :published="item.Published ?? undefined" />
          <p>{{ classification(item) }}</p>
          <div class="details hint">№{{ item.Seq }} · {{ item.FromInbox ? 'Из «Найдено»' : 'Вручную' }}</div>
          <div v-if="item.Subscriptions.length" class="feed-origins hint">
            Из лент:
            <ul>
              <li v-for="sub in item.Subscriptions.slice(0, 2)" :key="sub.ID">
                <a :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a>
              </li>
            </ul>
            <details v-if="item.Subscriptions.length > 2">
              <summary>Ещё {{ item.Subscriptions.length - 2 }}</summary>
              <ul>
                <li v-for="sub in item.Subscriptions.slice(2)" :key="sub.ID">
                  <a :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a>
                </li>
              </ul>
            </details>
          </div>
        </template>
      </div>
      <div v-if="!summary" class="states">
        <span v-for="badge in item.Badges" :key="badge.Label" class="badge" :class="badge.Value">{{ badge.Label }}</span>
      </div>
      <div class="actions">
        <a v-if="!summary && item.Original" class="btn extra" :href="item.Original" target="_blank" rel="noopener noreferrer"
          aria-label="Открыть оригинал" :aria-describedby="`article-${item.ID}`" title="Открыть оригинал"><Icon name="arrow-up-right" /></a>
        <a v-if="item.Readable" class="btn read-link" :href="`/articles/${item.ID}/read`" :aria-label="`Читать: ${item.Title}`" title="Читать">
          <Icon name="book-open" />
        </a>
        <form v-else-if="!summary && caps.processing && item.CanProcess" method="post" :action="`/articles/${item.ID}/jobs`">
          <input type="hidden" name="snapshot_id" value="0">
          <input v-if="requiresSeq" type="hidden" name="seq" :value="item.Seq">
          <button type="submit" class="btn" name="mode" value="process" :aria-label="`Обработать: ${item.Title}`" title="Обработать"><Icon name="play" /></button>
        </form>
        <InfoPanel :title="`Ещё: статья №${item.Seq}`" :label="`Ещё: ${item.Title}`">
          <template #trigger><Icon name="ellipsis" /></template>
          <div class="stack">
            <div>
              <strong>{{ item.Title }}</strong>
              <Metadata :author="item.Author" :site="item.Site" :published="item.Published ?? undefined" />
              <p>{{ classification(item) }}</p>
              <p>{{ item.Badges.map(b => b.Label).join(' · ') }}</p>
            </div>
            <div class="menu">
              <a class="btn" :href="`/articles/${item.ID}`"><Icon name="file-text" />Карточка статьи</a>
              <a v-if="item.Original" class="btn" :href="item.Original" target="_blank" rel="noopener noreferrer"><Icon name="arrow-up-right" />Открыть оригинал</a>
              <a v-if="item.Readable" class="btn" :href="`/articles/${item.ID}/read`"><Icon name="book-open" />Читать локально</a>
              <a v-if="item.HasHistory" class="btn" :href="`/articles/${item.ID}#history`"><Icon name="history" />История версий</a>
              <a v-if="caps.processing" class="btn" :href="`/articles/${item.ID}#processing-title`"><Icon name="activity" />Обработка статьи</a>
            </div>
            <div v-if="item.Subscriptions.length" class="menu hint">
              Из лент:
              <a v-for="sub in item.Subscriptions" :key="sub.ID" class="btn" :href="`/catalog?subscription_id=${sub.ID}`">{{ sub.Name }} · №{{ sub.ID }}</a>
            </div>
          </div>
        </InfoPanel>
      </div>
    </article>
  </div>
</template>
