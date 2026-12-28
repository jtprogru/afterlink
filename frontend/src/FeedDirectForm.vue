<script setup lang="ts">
import { onMounted, useTemplateRef } from 'vue'
import type { DirectFeed } from './feeds'
import FeedAddress from './FeedAddress.vue'
import FeedInterval from './FeedInterval.vue'

defineProps<{ feed?: DirectFeed; action?: 'edit' | 'replace' | 'restore'; candidates?: string[] }>()
const choices = useTemplateRef('choices')
onMounted(() => choices.value?.querySelector('input')?.focus())
</script>

<template>
  <form method="post" :action="feed ? `/feeds/${feed.ID}/${action}` : '/sources'" class="feed-fields">
    <input v-if="feed" type="hidden" name="revision" :value="feed.Revision" />
    <input v-else type="hidden" name="kind" value="direct" />
    <fieldset v-if="candidates?.length" ref="choices" class="feed-options">
      <legend>{{ candidates.length === 1 ? 'Найденная лента' : 'Выберите ленту' }}</legend>
      <p>Подписка ещё не создана. Проверьте адрес: лента может включать статьи из других разделов.</p>
      <label v-for="url in candidates" :key="url" class="check">
        <input type="radio" name="feed_url" :value="url" :checked="candidates.length === 1" required />{{ url }}
      </label>
    </fieldset>
    <FeedAddress v-else-if="action !== 'edit'" :replace="action === 'replace'" />
    <p v-if="action !== 'edit'" class="hint">В списке виден только хост. Полный адрес хранится до отключения последней подписки на эту ленту и может остаться в резервных копиях.</p>
    <template v-if="!action || action === 'edit'">
      <label class="field">Название (необязательно)<input name="name" maxlength="512" :value="feed?.Name" /></label>
      <FeedInterval :minutes="feed?.IntervalMinutes" />
      <p class="hint">{{ feed ? 'Изменение интервала затронет все подписки на эту ленту.' : 'Если лента уже подключена к разделу, сохранится её интервал.' }}</p>
    </template>
    <template v-if="action === 'restore'">
      <p>Введите прежний адрес ленты. После восстановления подписка будет на паузе.</p>
      <button type="submit" class="btn primary"><Icon name="undo-2" />Восстановить</button>
    </template>
    <template v-else-if="action === 'replace'">
      <p class="warning">Подписка на новый адрес будет на паузе. Новая лента получит прежнее название и интервал. У общей ленты сохранится её интервал, у архивной подписки — её настройки.</p>
      <label class="check"><input type="checkbox" required name="confirm" value="1" />Отписаться от №{{ feed?.ID }} с сохранением истории и добавить или восстановить указанную ленту</label>
      <button type="submit" class="btn primary"><Icon name="replace" />Заменить адрес</button>
    </template>
    <button v-else-if="action === 'edit'" type="submit" class="btn primary"><Icon name="check" />Сохранить</button>
    <template v-else>
      <p class="hint">«Добавить и проверить» включит подписку и запросит ленту. Ссылки появятся в «Найдено». Сами статьи не скачиваются.</p>
      <footer class="row">
        <button type="submit" class="btn primary" name="start" value="1"><Icon name="plus" />Добавить и проверить</button>
        <button type="submit" class="btn outline"><Icon name="pause" />Добавить на паузе</button>
      </footer>
    </template>
  </form>
</template>
