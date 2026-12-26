<script setup lang="ts">
import { ref, useId } from 'vue'

defineProps<{title:string; label?:string}>()
const id=useId(), visible=ref(false)
</script>

<template>
  <button type="button" class="btn" :aria-label="label || title" :title="label || title" :popovertarget="id" aria-haspopup="dialog"
    @click="($event.currentTarget as HTMLButtonElement).focus({preventScroll:true})">
    <slot name="trigger"><Icon name="info" /></slot>
  </button>
  <div :id="id" class="feed-pop" popover="auto" role="dialog" :aria-label="title" @beforetoggle="visible=($event as ToggleEvent).newState==='open'">
    <div class="section">
      <h2>{{ title }}</h2>
      <button class="btn" type="button" :popovertarget="id" popovertargetaction="hide" aria-label="Закрыть" title="Закрыть" autofocus><Icon name="x" /></button>
    </div>
    <slot v-if="visible" />
  </div>
</template>
<style scoped>
.feed-pop {overflow:auto;overflow-wrap:anywhere;white-space:normal;text-align:start}
.section {margin-bottom:1rem}
h2 {min-width:0}
</style>
