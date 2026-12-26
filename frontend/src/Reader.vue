<script setup lang="ts">
import { back, time } from './ui'
import { htmlOrigin, type ArticleMeta, type ArticleVersion } from './article'

interface Reader {
  Meta: ArticleMeta
  Version: ArticleVersion
  Current: boolean
  Original: string
  CardURL: string
  Prefix: string
  Content: string
}

defineProps<{ data: Reader }>()
const sizes = [
  ['small', 'Мелкий шрифт', 'a-arrow-down'],
  ['normal', 'Обычный шрифт', 'type'],
  ['large', 'Крупный шрифт', 'a-arrow-up'],
]
</script>

<template>
  <article class="reading panel">
    <div class="row">
      <button type="button" class="btn back" @click="back(data.CardURL)"><Icon name="arrow-left" />Назад</button>
      <a class="btn" :href="data.CardURL"><Icon name="file-text" />К карточке статьи</a>
      <div class="grow"></div>
      <fieldset class="views">
        <legend class="sr">Размер текста</legend>
        <label v-for="[size, label, icon] in sizes" :key="size" :for="`text-${size}`" :title="label">
          <input :id="`text-${size}`" type="radio" name="text-size" :value="size" :checked="size === 'normal'" :aria-label="label">
          <Icon :name="icon" />
        </label>
      </fieldset>
      <a class="btn" :href="`${data.CardURL}#snapshot-${data.Version.ID}`" title="К истории версий" aria-label="К истории версий"><Icon name="history" /></a>
    </div>
    <h1>{{ data.Meta.Title }}</h1>
    <Metadata :author="data.Meta.Author" :site="data.Meta.Site" :published="data.Meta.Published ?? undefined" />
    <p class="hint">{{ [...data.Meta.Topics, ...data.Meta.Types, `Сложность: ${data.Meta.Complexity}`].join(' · ') }}</p>
    <p class="hint">Локальная копия · Версия №{{ data.Version.ID }} · {{ data.Current ? 'Текущая' : 'Из истории' }} · {{ time(data.Version.CreatedAt) }} · {{ htmlOrigin(data.Version.Origin) }}</p>
    <hr>
    <!-- Только фрагмент, заново построенный article.Reader по белому списку, без исходного HTML. -->
    <div class="prose" v-html="data.Content"></div>
    <hr>
    <footer>
      <div class="row">
        <a class="btn" :href="`${data.Prefix}/files/html`" download><Icon name="file-code" />Скачать HTML</a>
        <a v-if="data.Version.HasMD" class="btn" :href="`${data.Prefix}/files/md`" download><Icon name="file-down" />Скачать Markdown</a>
        <a class="btn outline" :href="data.Original" target="_blank" rel="noopener noreferrer"><Icon name="arrow-up-right" />Оригинал</a>
      </div>
      <p class="hint">Вне Afterlink скачанные файлы могут обращаться в сеть.</p>
    </footer>
  </article>
</template>
