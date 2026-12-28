<script setup lang="ts">
import { computed } from 'vue'
import { caps, time } from './ui'
import { states, type DirectFeed, type SectionFeed } from './feeds'
import FeedInterval from './FeedInterval.vue'

const props = defineProps<{ feed: DirectFeed | SectionFeed }>()
const section = computed(() => 'FeedID' in props.feed ? props.feed : null)
const direct = computed(() => 'URLMask' in props.feed ? props.feed : null)
const address = computed(() => section.value ? `/sources/feeds/${section.value.FeedID}` : `/feeds/${props.feed.ID}`)
const control = computed(() => section.value ? `/subscriptions/${props.feed.ID}` : address.value)
const enabled = computed(() => ['active', 'priming'].includes(props.feed.State))
const writable = computed(() => !caps.readOnly && (section.value ? caps.sources : caps.directFeeds))
</script>

<template>
  <section :aria-label="`Подписка №${feed.ID}`" class="subscription">
    <div class="meta">
      <span v-if="section">Подписка №{{ feed.ID }}</span>
      <span>{{ feed.Host }}</span><span v-if="feed.Format">{{ feed.Format }}</span>
      <span>Каждые {{ feed.IntervalMinutes }} мин</span>
      <span>Последняя попытка: {{ feed.LastAttempt ? time(feed.LastAttempt) : 'Проверки не было' }}</span>
    </div>
    <strong>{{ states[feed.State] }}</strong>
    <div v-if="direct?.URLMask" class="error">Вместо ленты указан адрес раздела с /*. Опрос остановлен. Найдите RSS или Atom через «Найти ленту» и замените адрес.</div>
    <template v-else-if="feed.State !== 'retired'">
      <p v-if="feed.Summary">{{ feed.Summary }}</p>
      <p v-if="direct?.LeaseUntil && enabled">Идёт проверка до {{ time(direct.LeaseUntil) }}</p>
      <p v-if="feed.Retry">Повтор не раньше {{ time(feed.Retry) }}<span v-if="direct?.Attempts"> · Попыток: {{ direct.Attempts }}</span></p>
      <p v-if="feed.LimitedUntil">HTTP 429: общая пауза до {{ time(feed.LimitedUntil) }}</p>
      <div v-if="feed.Error" class="error">{{ feed.Error }} · Ошибок подряд: {{ feed.ErrorCount }}. {{ feed.Blocked ? 'Проверки заблокированы.' : '' }}</div>
      <p v-if="feed.State !== 'active'" class="hint">
        {{ section ? 'Первый выпуск после включения задаст границу и не добавится.' : 'После первой успешной проверки в «Найдено» попадут ещё не встречавшиеся ссылки из текущего выпуска независимо от даты.' }}
      </p>
    </template>
    <div class="row controls">
      <InfoPanel :title="`Подписка №${feed.ID}`" label="Подробности">
        <div class="feed-fields">
          <h3>{{ direct?.Name || feed.Host }}</h3>
          <dl>
            <dt>Состояние</dt><dd>{{ states[feed.State] }}</dd>
            <dt>Хост</dt><dd>{{ feed.Host || 'Нет данных' }}</dd>
            <dt>Формат</dt><dd>{{ feed.Format || 'Нет данных' }}</dd>
            <dt>Интервал</dt><dd>{{ feed.IntervalMinutes }} мин</dd>
            <dt>Попытка</dt><dd>{{ feed.LastAttempt ? time(feed.LastAttempt) : 'Проверки не было' }}</dd>
            <dt>Последний успех</dt><dd>{{ time(feed.LastSuccess) }}</dd>
            <template v-if="direct?.EnabledAt"><dt>Включение</dt><dd>{{ time(direct.EnabledAt) }}</dd></template>
            <dt>Первый выпуск</dt><dd>{{ time(feed.Baseline) }}</dd>
            <template v-if="enabled && !direct?.URLMask && !feed.Blocked">
              <dt>Плановый срок</dt><dd>{{ time(feed.Next) }}</dd>
              <template v-if="feed.Retry"><dt>Повтор не раньше</dt><dd>{{ time(feed.Retry) }}</dd></template>
              <template v-if="feed.LimitedUntil"><dt>HTTP 429 до</dt><dd>{{ time(feed.LimitedUntil) }}</dd></template>
            </template>
          </dl>
          <p v-if="feed.Summary">{{ feed.Summary }}</p>
          <p v-if="feed.Error" class="error">{{ feed.Error }}</p>
        </div>
      </InfoPanel>
      <a v-if="caps.inbox" class="btn" :href="`/inbox?subscription_id=${direct?.SubscriptionID ?? feed.ID}&state=all`"><Icon name="inbox" />Показать находки</a>
      <template v-if="writable && feed.State !== 'retired'">
        <template v-if="!direct?.URLMask">
          <form method="post" :action="`${control}/${enabled ? 'pause' : 'enable'}`" :aria-label="`Подписка №${feed.ID}`">
            <input type="hidden" name="revision" :value="feed.Revision" />
            <button type="submit" class="btn outline"><Icon :name="enabled ? 'pause' : 'play'" />{{ enabled ? 'Пауза' : 'Включить' }}</button>
          </form>
          <Modal v-if="feed.Blocked || enabled" :title="`${feed.Blocked ? 'Разблокировать' : 'Проверить'} ленту №${section?.FeedID ?? feed.ID}`"
            :label="feed.Blocked ? 'Снять блокировку' : 'Проверить сейчас'" :icon="feed.Blocked ? 'lock-open' : 'refresh-cw'">
            <form method="post" :action="`${address}/${feed.Blocked ? 'unblock' : 'poll'}`" class="feed-fields">
              <input type="hidden" name="revision" :value="feed.Revision" />
              <p v-if="feed.Blocked">Проверьте адрес и условия доступа у издателя.</p>
              <label class="check"><input type="checkbox" required name="confirm" value="1" />
                {{ feed.Blocked ? 'Настройки проверены' : section ? 'Запросить ленту для всех её включённых подписок' : 'Подтверждаю запрос ленты' }}
              </label>
              <button type="submit" class="btn primary"><Icon :name="feed.Blocked ? 'lock-open' : 'refresh-cw'" />{{ feed.Blocked ? 'Снять блокировку' : 'Проверить сейчас' }}</button>
            </form>
          </Modal>
        </template>
        <Modal v-if="section" :title="`Интервал ленты №${section.FeedID}`" label="Интервал" icon="timer">
          <form method="post" :action="`${address}/interval`" class="feed-fields">
            <input type="hidden" name="revision" :value="feed.Revision" />
            <p>Общий интервал для подписок: {{ section.Shared }}</p>
            <FeedInterval :minutes="feed.IntervalMinutes" />
            <button type="submit" class="btn primary"><Icon name="timer" />Изменить общий интервал</button>
          </form>
        </Modal>
        <Modal :title="`${section ? 'Отсоединить подписку' : 'Отписаться от ленты'} №${feed.ID}`" :label="section ? 'Отсоединить' : 'Отписаться'" icon="unlink">
          <form method="post" :action="`${control}/retire`" class="feed-fields">
            <input type="hidden" name="revision" :value="feed.Revision" />
            <p class="warning">Подписка перейдёт в архив вместе с историей находок. {{ section ? 'Для подключения нужно снова ввести адрес.' : 'Адрес удалится из базы, если у ленты не останется других подписок вне архива. Ссылка у издателя продолжит действовать.' }}</p>
            <button type="submit" class="btn destructive"><Icon name="unlink" />{{ section ? 'Отсоединить' : 'Отписаться' }}</button>
          </form>
        </Modal>
      </template>
      <slot v-if="writable" />
    </div>
  </section>
</template>

<style scoped>
.subscription { margin-block-start: .5rem; overflow-wrap: anywhere }
.subscription + .subscription { padding-block-start: 1rem; border-block-start: 1px solid var(--line) }
.controls { margin-block-start: .5rem; gap: .4rem }
</style>
