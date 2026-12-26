<script setup lang="ts">
defineProps<{ optional?: boolean; blog?: boolean; replace?: boolean }>()
</script>

<template>
  <label class="field">
    {{ blog ? 'Адрес блога' : replace ? 'Новый адрес RSS или Atom' : 'Адрес RSS или Atom' }} (HTTPS){{ optional ? ' — необязательно' : '' }}
    <input type="url" :name="blog ? 'blog_url' : 'feed_url'" :required="!optional" maxlength="8192" autocomplete="off"
      autocorrect="off" autocapitalize="none" spellcheck="false" />
  </label>
</template>
