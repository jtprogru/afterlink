<script setup lang="ts">
defineProps<{ site: string; sites: string[]; autofocus?: boolean }>()
</script>

<template>
  <div class="field">
    <label for="site">Сайт</label>
    <span class="hint" id="site-help">Точный домен без https://</span>
    <input id="site" name="site" list="sites" :value="site" placeholder="Все сайты" aria-describedby="site-help"
      inputmode="url" autocorrect="off" autocapitalize="none" spellcheck="false" :autofocus="autofocus">
    <datalist id="sites">
      <option v-for="host in sites" :key="host" :value="host"></option>
    </datalist>
  </div>
</template>
