<script setup lang="ts">
import { computed, nextTick, onMounted, ref, shallowRef, watch } from 'vue'
import { busy, error, go, href, loading, time } from './ui'
import type { ProcessingData, Schedule } from './processing'

const props = defineProps<{ data: ProcessingData }>()
const batchDialog = ref<{ open(): void }>()
const scheduleDialog = ref<{ open(): void }>()
// Обновление очереди не заменяет проверенный состав или параметры формы.
const preview = shallowRef(props.data.Preview)
const limit = ref(preview.value.Limit)
const recalculate = ref(false)
let starting = false
watch(busy, pending => {
  if (!pending && starting) {
    starting = false
    recalculate.value = true
  }
})
const plan = shallowRef(props.data.Checked ? props.data.Plan : null)
const period = ref(props.data.Plan.Period)
const zone = ref(props.data.Plan.Zone)
const cap = ref(props.data.Plan.Cap)
const checked = computed(() => plan.value && period.value === plan.value.Period &&
  zone.value === plan.value.Zone && cap.value === plan.value.Cap)

onMounted(() => {
  if (props.data.BatchID) return
  if (props.data.Checked && !props.data.Schedule) scheduleDialog.value?.open()
  else if (new URLSearchParams(location.search).has('limit')) batchDialog.value?.open()
})

async function calculate() {
  await go(href({ limit: limit.value, period: null, zone: null, cap: null }))
  await nextTick()
  if (!error.value && props.data.Preview.Limit === limit.value) {
    preview.value = props.data.Preview
    recalculate.value = false
  }
}

async function checkSchedule() {
  await go(href({ period: period.value, zone: zone.value, cap: cap.value, limit: null }))
  await nextTick()
  if (!error.value && props.data.Checked) plan.value = props.data.Plan
}

const scheduleChanged = ref(false)
watch(() => props.data.Schedule?.ID, () => {
  plan.value = null
  scheduleChanged.value = !!document.querySelector('dialog[open] #schedule')
})

function nextTime(schedule: Schedule) {
  if (!schedule.NextAt) return 'Нет данных'
  try {
    return new Date(schedule.NextAt).toLocaleString('ru-RU', { timeZone: schedule.Zone, timeZoneName: 'short' })
  } catch {
    // В браузере может не быть новой зоны из серверной базы часовых поясов.
    return time(schedule.NextAt)
  }
}
</script>

<template>
  <div class="row processing-actions">
    <Modal ref="scheduleDialog" title="Расписание" :label="data.Schedule ? 'Расписание включено' : 'Расписание'">
      <template #trigger><Icon name="calendar-clock" />Расписание{{ data.Schedule ? ' включено' : '' }}</template>
      <div id="schedule" class="stack">
        <p>Расписание создаёт партии из новых статей в библиотеке. Оно не управляет опросом RSS и Atom.</p>
        <template v-if="data.Schedule">
          <p>Расписание №{{ data.Schedule.ID }}: каждые {{ data.Schedule.Period }} мин, до {{ data.Schedule.Cap }} статей.
            Ближайший запуск: {{ nextTime(data.Schedule) }} ({{ data.Schedule.Zone }}).</p>
          <div v-if="scheduleChanged" role="status">Расписание изменилось. Проверьте новые параметры.
            <button type="button" class="btn outline" @click="scheduleChanged = false"><Icon name="check" />Параметры проверены</button>
          </div>
          <form v-else method="post" action="/processing/schedule/disable" aria-label="Отключение расписания">
            <input type="hidden" name="schedule_id" :value="data.Schedule.ID">
            <button type="submit" class="btn outline" :disabled="busy"><Icon name="power" />Выключить расписание</button>
          </form>
          <p class="hint">Отключение не отменит уже созданные задания.</p>
        </template>
        <template v-else>
          <p>Расписание выключено. В него попадут только статьи, добавленные после включения.</p>
          <form method="get" action="/processing" class="stack schedule-form" aria-label="Проверка расписания" @submit.prevent.stop="checkSchedule">
            <label class="field" for="period">Период, минут
              <input id="period" v-model="period" type="number" min="1" max="525600" name="period" required autofocus>
            </label>
            <label class="field" for="zone">Часовой пояс
              <select id="zone" v-model="zone" name="zone" required>
                <option v-for="item in data.Zones" :key="item">{{ item }}</option>
              </select>
            </label>
            <label class="field" for="cap">Лимит статей
              <input id="cap" v-model="cap" name="cap" inputmode="numeric" pattern="[0-9]*[1-9][0-9]*" required>
            </label>
            <button type="submit" class="btn" :class="checked ? 'outline' : 'primary'" :disabled="busy || loading"><Icon name="calendar-clock" />Проверить расписание</button>
          </form>
          <template v-if="plan && checked">
            <p role="status">Каждые {{ plan.Period }} мин. Ближайший запуск при включении сейчас: {{ nextTime(plan) }} ({{ plan.Zone }}). Сейчас попадут: 0. Лимит: {{ plan.Cap }}.</p>
            <form method="post" action="/processing/schedule" aria-label="Включение расписания">
              <input type="hidden" name="period" :value="plan.Period">
              <input type="hidden" name="zone" :value="plan.Zone">
              <input type="hidden" name="cap" :value="plan.Cap">
              <button type="submit" class="btn primary" :disabled="busy"><Icon name="check" />Включить расписание</button>
            </form>
          </template>
          <p v-else-if="plan" role="status">Параметры изменились. Проверьте расписание ещё раз.</p>
        </template>
        <p class="hint">Внешний таймер должен вызывать <code>{{ data.TimerCommand }}</code>. Команда только ставит задания в очередь.</p>
      </div>
    </Modal>
    <Modal ref="batchDialog" title="Новая партия" primary>
      <template #trigger><Icon name="plus" />Новая партия</template>
      <div class="stack">
        <form method="get" action="/processing" class="stack" aria-label="Расчёт партии" @submit.prevent.stop="calculate">
          <label class="field" for="limit">Первые N (пусто — все ожидающие)
            <input id="limit" v-model="limit" name="limit" inputmode="numeric" pattern="[0-9]*[1-9][0-9]*" placeholder="Все ожидающие" autofocus>
          </label>
          <button type="submit" class="btn outline" :disabled="busy || loading"><Icon name="calculator" />Рассчитать</button>
        </form>
        <template v-if="!recalculate && limit === preview.Limit">
          <p role="status"><strong>В партию войдут: {{ preview.Count }}.</strong> Нужна загрузка HTML: {{ preview.Requests }}.</p>
          <p class="hint">Исключены: сохранены — {{ preview.Saved }}, заняты — {{ preview.Busy }}, требуют проверки — {{ preview.Check }}, с ошибками — {{ preview.Failed }}, недоступны без копии — {{ preview.Missing }}.</p>
          <p v-if="preview.Estimate" class="hint">{{ preview.Estimate }}</p>
          <form v-if="preview.Count" id="start-batch" method="post" action="/processing/batches" aria-label="Запуск рассчитанной партии" @submit="starting = true">
            <input type="hidden" name="mode" value="waiting">
            <input type="hidden" name="limit" :value="preview.Count">
            <input type="hidden" name="expected" :value="preview.Expected">
            <button type="submit" class="btn primary" :disabled="busy"><Icon name="play" />Обработать ожидающие ({{ preview.Count }})</button>
          </form>
        </template>
        <p v-if="recalculate || limit !== preview.Limit || preview.Expected !== data.Preview.Expected" id="recalculate" role="status">Данные изменились. Нажмите «Рассчитать», чтобы обновить состав партии.</p>
      </div>
    </Modal>
  </div>
</template>
