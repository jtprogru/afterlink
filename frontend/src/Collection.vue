<script setup lang="ts">
import { caps, useView } from './ui'
import type { CatalogItem } from './catalog'
import ArticleList from './ArticleList.vue'

defineProps<{ data: { Items: CatalogItem[]; ExcludeUnavailable: boolean } }>()
const view = useView('collection')
</script>

<template>
  <header class="heading">
    <h1>Подборка</h1>
    <a class="btn outline" href="/collection"><Icon name="shuffle" />Перемешать</a>
  </header>
  <section id="collection" class="listing" aria-label="Статьи для чтения">
    <div class="tools row">
      <p class="hint grow">До пяти статей с локальной копией HTML и Markdown.<span v-if="data.ExcludeUnavailable"> Статьи с недоступным оригиналом в подборку не попадают.</span></p>
      <Views v-if="data.Items.length" v-model="view" />
    </div>
    <ArticleList v-if="data.Items.length" :items="data.Items" />
    <div v-else class="empty">
      <Icon name="book-marked" />
      <h2>В этой подборке нет статей.</h2>
      <a class="btn outline" href="/catalog"><Icon name="library-big" />Открыть каталог</a>
      <a v-if="caps.processing" class="btn outline" href="/processing">К обработке <Icon name="arrow-right" /></a>
    </div>
  </section>
</template>
