<script setup lang="ts">
import { nextTick, onMounted, ref, shallowRef, useTemplateRef } from 'vue'
import { busy, error, go, loading, message, route, submit } from './ui'

interface Preview {
  ID: string; Name: string; Host: string; Token: string
  Observations: number; Total: number; Removed: number; Shared: number
  KeptArticle: number; KeptSkipped: number; KeptReaction: number
}
const { id } = defineProps<{ id: string }>()
const path = `/feeds/${id}/delete`
const archive = route.value
const form = useTemplateRef('form')
const preview = shallowRef<Preview>()
const problem = ref('')
const waiting = ref(false)
const missing = `Подписка №${id} не найдена.`
const unknown = 'Результат удаления неизвестен. Не удалось проверить состояние подписки.'
const temporary = 'Удаление временно недоступно. Проверьте состояние подписки позже.'

function findings(count: number) {
  const plural = new Intl.PluralRules('ru').select(count)
  return `${count} ${plural === 'one' ? 'находка' : plural === 'few' ? 'находки' : 'находок'}`
}

async function finish(text: string) {
  await go(archive, true)
  if (location.pathname === '/sources') message.value = text
}

function focusClose() {
  const dialog = form.value?.closest('dialog')
  if (!dialog?.open) return
  dialog.querySelector('button')?.focus()
  dialog.scrollTop = 0
}

async function warn(text: string) {
  if (!form.value?.closest('dialog')?.open) { error.value = text; return }
  problem.value = text
  await nextTick()
  focusClose()
}

async function read(reason: 'open' | 'changed' | 'unknown' = 'open') {
  waiting.value = true
  if (problem.value) focusClose()
  problem.value = ''
  try {
    const response = await fetch('/api/ui/v1' + path, { mode: 'same-origin', redirect: 'error', signal: AbortSignal.timeout(20000) })
    const { screen, data }: { screen: string; data: Preview } = await response.json()
    if (archive !== route.value || reason === 'open' && !form.value?.closest('dialog')?.open) return
    if (response.status === 404) return finish(missing)
    if (response.status === 409) return finish(`Подписка №${id} уже не в архиве.`)
    if (!response.ok || screen !== 'feed_delete' || data.ID !== id || !data.Token ||
      ![data.Observations, data.Total, data.Removed, data.Shared, data.KeptArticle, data.KeptSkipped, data.KeptReaction]
        .every(value => Number.isSafeInteger(value) && value >= 0) ||
      data.Total !== data.Removed + data.Shared + data.KeptArticle + data.KeptSkipped + data.KeptReaction) throw Error()
    preview.value = data
    if (reason === 'changed') await warn('Подтверждение устарело или состав изменился. Проверьте новый расчёт и подтвердите удаление заново.')
    if (reason === 'unknown') await warn(`Подписка №${id} по-прежнему в архиве. Проверьте расчёт перед новым подтверждением.`)
  } catch {
    if (archive === route.value && (reason !== 'open' || form.value?.closest('dialog')?.open))
      await warn(reason === 'unknown' ? unknown : temporary)
  } finally { waiting.value = false }
}

async function remove(event: SubmitEvent) {
  if (busy.value || loading.value || !preview.value) return event.preventDefault()
  const request = submit(event)
  preview.value = undefined
  problem.value = ''
  const status = await request
  if (archive !== route.value || status === undefined || status === 200) return
  if (status === 404) return finish(missing)
  if (status === 409) return read('changed')
  if (status === 503) return warn(temporary)
  if (!status || status >= 500) return read('unknown')
  await warn('Подтверждение недействительно или удаление недоступно. Проверьте состояние подписки заново.')
}

onMounted(() => read())
</script>

<template>
  <form ref="form" class="feed-fields" method="post" :action="path" @submit.stop="remove">
    <p v-if="problem" role="alert">{{ problem }}</p>
    <p v-if="waiting || busy">{{ waiting ? 'Проверяем подписку…' : 'Удаляем подписку…' }}</p>
    <template v-else-if="preview">
      <h3>{{ preview.Name || 'Без названия' }} · {{ preview.Host }}</h3>
      <p>Наблюдений: {{ preview.Observations }}. Всего находок: {{ preview.Total }}.</p>
      <p><strong>Удалится {{ findings(preview.Removed) }}.</strong> <template v-if="preview.Removed">Это новые находки без статьи, отметки и других подписок.</template></p>
      <div v-if="preview.Total">
        <p>Останутся с другими подписками: {{ preview.Shared }}.</p>
        <p>Останутся без подписок: {{ preview.KeptArticle + preview.KeptSkipped + preview.KeptReaction }}.</p>
        <ul>
          <li>Со статьёй: {{ preview.KeptArticle }}</li>
          <li>Пропущенные: {{ preview.KeptSkipped }}</li>
          <li>С отметкой: {{ preview.KeptReaction }}</li>
        </ul>
        <p class="hint">Каждая находка учтена один раз. У оставшихся находок могут сохраниться исходные данные публикации.</p>
      </div>
      <p>Статьи не удалятся. История других подписок сохранится.</p>
      <p class="warning" :id="`loss-${id}`">История этой подписки исчезнет навсегда. Повторное добавление ленты её не вернёт.</p>
      <input type="hidden" name="token" :value="preview.Token" />
      <label class="check" :for="`confirm-${id}`">
        <input :id="`confirm-${id}`" type="checkbox" required autocomplete="off" name="confirm" value="1" :aria-describedby="`loss-${id}`" />Подтверждаю удаление без возможности отмены
      </label>
    </template>
    <footer class="row">
      <button type="button" class="btn outline" @click="form?.closest('dialog')?.close()">{{ busy ? 'Закрыть' : 'Отмена' }}</button>
      <button v-if="preview && !busy" type="submit" class="btn destructive"><Icon name="trash-2" />Удалить навсегда</button>
      <button v-else-if="!waiting && !busy" type="button" class="btn" @click="read()"><Icon name="refresh-cw" />Проверить заново</button>
    </footer>
  </form>
</template>
