<script setup lang="ts">
import { computed } from 'vue'
import { back } from './ui'

interface FragmentData {
  ID: string
  SnapshotID: string
  Title: string
  Section: string
  Before: string
  Text: string
  After: string
}

const props = defineProps<{ data: FragmentData }>()
const files = computed(() => `/api/ui/v1/articles/${props.data.ID}/snapshots/${props.data.SnapshotID}/files`)
</script>

<template>
  <article class="reading panel">
    <div class="row">
      <button type="button" class="btn back" @click="back('/search')"><Icon name="arrow-left" />К результатам</button>
      <div class="grow"></div>
      <a class="btn primary" :href="`/articles/${data.ID}/read?snapshot_id=${data.SnapshotID}`"><Icon name="book-open" />Читать локально</a>
    </div>
    <div class="eyebrow">Проверка фрагмента</div>
    <h1>{{ data.Title || `Статья №${data.ID}` }}</h1>
    <div class="meta">
      <span>Версия {{ data.SnapshotID }}</span><span>Исходный текст Markdown</span>
      <span v-if="data.Section">{{ data.Section }}</span>
    </div>
    <hr>
    <div class="fragment">
      <template v-if="data.Before"><h2>Перед фрагментом</h2><pre>{{ data.Before }}</pre></template>
      <h2>Фрагмент</h2>
      <pre>{{ data.Text }}</pre>
      <template v-if="data.After"><h2>После фрагмента</h2><pre>{{ data.After }}</pre></template>
    </div>
    <hr>
    <footer>
      <div class="row">
        <a class="btn" :href="`${files}/html`" download><Icon name="file-code" />Скачать HTML</a>
        <a class="btn" :href="`${files}/md`" download><Icon name="file-down" />Скачать Markdown</a>
        <a class="btn outline" :href="`/articles/${data.ID}?snapshot_id=${data.SnapshotID}`"><Icon name="file-text" />Карточка</a>
      </div>
      <p class="hint">Вне Afterlink скачанные файлы могут обращаться в сеть.</p>
    </footer>
  </article>
</template>
