<script setup lang="ts">
import type { SourceRule } from './feeds'
import FeedAddress from './FeedAddress.vue'
import FeedInterval from './FeedInterval.vue'

defineProps<{ rule?: SourceRule; attach?: boolean }>()
</script>

<template>
  <form method="post" :action="rule ? `/sources/${rule.ID}/${attach ? 'subscriptions' : 'edit'}` : '/sources'"
    class="feed-fields">
    <input v-if="rule" type="hidden" name="revision" :value="rule.Revision" />
    <input v-else type="hidden" name="kind" value="section" />
    <template v-if="!attach">
      <label class="field">Название<input name="name" :value="rule?.Name" maxlength="512" required /></label>
      <label class="field">Домашний адрес<input name="home_url" type="url" :value="rule?.HomeURL" maxlength="8192" required /></label>
      <label class="field">Точный хост<input name="host" :value="rule?.Host" placeholder="blog.example" spellcheck="false" autocapitalize="none" maxlength="253" required /></label>
      <label class="field">Начало пути<input name="path_prefix" :value="rule?.PathPrefix" placeholder="/team/" spellcheck="false" autocapitalize="none" maxlength="8192" required /></label>
      <p class="hint">Поддомены не включаются. Для всего сайта укажите /. Путь /team/ не включает /team-two/.</p>
      <p v-if="rule" class="warning">Изменение области установит новую границу включённых подписок.</p>
      <label class="field">Вопрос (необязательно)<input name="question" :value="rule?.Question" maxlength="4096" /></label>
    </template>
    <template v-if="!rule || attach">
      <FeedAddress :optional="!rule" />
      <FeedInterval />
      <p class="hint">Общая лента сохранит свой интервал. После добавления включите подписку отдельно.</p>
    </template>
    <p class="hint">Только открытые HTTPS-адреса без ключей и паролей.</p>
    <button class="btn primary" type="submit"><Icon :name="attach ? 'rss' : rule ? 'check' : 'plus'" />{{ attach ? 'Подключить' : rule ? 'Сохранить' : 'Добавить источник' }}</button>
  </form>
</template>
