<script setup lang="ts">
import { date } from './ui'
defineProps<{author?:string|null;site?:string|null;published?:string|number|null}>()
</script>
<template>
  <div v-if="author || site || published" class="meta">
    <span v-if="author">{{ author }}</span><span v-if="site">{{ site }}</span>
    <span v-if="published">Опубликовано: <time>{{ date(published) }}</time></span>
  </div>
</template>
