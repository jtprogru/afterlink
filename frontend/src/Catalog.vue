<script setup lang="ts">
import { computed, onMounted, ref, useTemplateRef } from 'vue'
import { caps, href, time, useView } from './ui'
import type { CatalogItem, CatalogOption, CatalogSummary } from './catalog'
import ArticleList from './ArticleList.vue'
import SiteFilter from './SiteFilter.vue'

interface Catalog extends CatalogSummary {
  Items: CatalogItem[]
  RequiresSeq: boolean
  Paging: { Page: number; Size: number; HasNext: boolean; Total: number }
  CatalogTotal: number
  Start: number
  End: number
  Status: string
  Sort: string
  Current: string
  Included: boolean
  Fields: { Key: string; Label: string; Current: string; Options: CatalogOption[] }[]
  Values: Record<string, string>
  Applied: CatalogOption[]
  Labels: Record<string, string>
  Sizes: number[]
  Statuses: string[]
  Flags: string[]
}
const props = defineProps<{ data: Catalog }>()
const view = useView('catalog')
const query = ref(props.data.Values.q ?? '')
const sort = ref(props.data.Sort)
const modal = useTemplateRef<{ open(): Promise<void> }>('modal')
const filters = computed(() => Object.entries(props.data.Values).filter(([key]) => key !== 'q' && key !== 'sort'))
const title = computed(() => props.data.Values.missing ? 'Недоступны без копии'
  : props.data.Missing !== null && props.data.Values.unavailable ? 'Все недоступные оригиналы' : 'Каталог')

// Ссылка «Все тематики» на обзоре ведёт прямо к полю в фильтрах.
onMounted(async () => {
  const key = location.hash.slice(1)
  if (!props.data.Fields.some(field => field.Key === key)) return
  await modal.value?.open()
  document.getElementById(key)?.focus()
})
</script>

<template>
  <header class="heading">
    <h1>{{ title }}</h1>
    <div class="row">
      <a v-if="data.Values.missing" class="btn outline" href="/catalog"><Icon name="library-big" />Вернуться в каталог</a>
      <a v-else-if="data.Missing !== null" class="btn" href="/catalog?missing=1"><Icon name="circle-alert" />Недоступны без копии: {{ data.Missing }}</a>
      <a v-if="caps.processing && data.Heartbeat" class="signal hint" href="/processing" :title="`Последний сигнал: ${time(data.Heartbeat)}`">
        <span :class="{ online: data.Online }">{{ data.Online ? 'Обработчик активен' : 'Нет сигнала обработчика' }}</span>
      </a>
      <a class="btn outline" href="/search"><Icon name="text-search" />По тексту</a>
    </div>
  </header>
  <section id="articles" class="listing" aria-label="Статьи в каталоге">
    <div class="tools row">
      <search id="filters" class="row grow" aria-label="Фильтры каталога">
        <form id="catalog-search" action="/catalog#articles" method="get" class="local grow">
          <input v-for="[key, value] in filters" :key="key" type="hidden" :name="key" :value="value">
          <Icon name="search" />
          <label class="sr" for="search">Название или автор</label>
          <input id="search" v-model="query" type="search" name="q" placeholder="Название или автор" spellcheck="false" autocapitalize="none" autocorrect="off">
          <button type="submit" class="btn" aria-label="Найти"><Icon name="arrow-right" /></button>
        </form>
        <div id="filters-more">
          <Modal ref="modal" title="Фильтры">
            <template #trigger><Icon name="sliders-horizontal" />Фильтры</template>
            <form method="get" action="/catalog#articles" class="stack" aria-label="Расширенные фильтры">
              <input type="hidden" name="q" :value="query">
              <input type="hidden" name="sort" :value="sort">
              <div class="fields">
                <template v-for="field in data.Fields" :key="field.Key">
                  <SiteFilter v-if="field.Key === 'site'" :site="field.Current" :sites="field.Options.map(option => option.Value)" />
                  <label v-else :for="field.Key" class="field">{{ field.Label }}
                    <select :id="field.Key" :name="field.Key" :value="field.Current" :autofocus="field.Key === 'topic'">
                      <option value="">Все</option>
                      <option v-for="option in field.Options" :key="option.Value" :value="option.Value">{{ option.Label }}</option>
                    </select>
                  </label>
                </template>
                <label class="field" for="status">Статус
                  <select id="status" name="status" :value="data.Status">
                    <option v-for="status in data.Statuses" :key="status" :value="status">{{ data.Labels[status] }}</option>
                  </select>
                </label>
                <label class="field" for="size">На странице
                  <select id="size" name="size" :value="data.Paging.Size">
                    <option v-for="size in data.Sizes" :key="size" :value="size">{{ size }}</option>
                  </select>
                </label>
                <div class="checks">
                  <label v-for="flag in data.Flags" :key="flag" class="check" :for="flag">
                    <input :id="flag" type="checkbox" :name="flag" value="1" :checked="data.Values[flag] === '1'">{{ data.Labels[flag] }}
                  </label>
                </div>
              </div>
              <footer class="row">
                <a class="btn" href="/catalog#articles"><Icon name="rotate-ccw" />Сбросить</a>
                <button class="btn primary" type="submit"><Icon name="check" />Применить</button>
              </footer>
            </form>
          </Modal>
        </div>
        <label class="field" for="sort"><span class="sr">Сортировка</span>
          <select id="sort" v-model="sort" form="catalog-search" name="sort">
            <option value="added">По добавлению</option>
            <option value="published">По публикации</option>
            <option value="title">По названию</option>
          </select>
        </label>
        <button form="catalog-search" class="btn outline" type="submit" aria-label="Применить сортировку"><Icon name="check" /></button>
      </search>
      <Views v-model="view" />
    </div>
    <div v-if="data.Applied.length" id="applied" class="row applied">
      <strong>Найдено {{ data.Paging.Total }} из {{ data.CatalogTotal }}</strong>
      <a v-for="filter in data.Applied" :key="filter.Value" class="btn chip" :href="filter.Value" :aria-label="`Снять: ${filter.Label}`">
        {{ filter.Label }}<span v-if="filter.Label === data.Labels.attention"> (ошибки или проверка)</span><Icon name="x" />
      </a>
      <a class="btn" href="/catalog#articles"><Icon name="rotate-ccw" />Сбросить</a>
    </div>
    <nav id="metrics" class="tabs quick-filters" aria-label="Фильтр по статусу">
      <a v-for="status in data.Statuses" :id="`metric-${status}`" :key="status" :href="href({ status, page: null })"
        :aria-current="data.Current === status ? 'true' : undefined" :class="{ included: data.Included && (status === 'check' || status === 'errors') }">
        {{ data.Labels[status] }} <span>{{ data.Counts[status] ?? 0 }}</span>
      </a>
    </nav>
    <template v-if="data.Items.length">
      <p class="range hint" role="status">Показано {{ data.Start }}–{{ data.End }} из {{ data.Paging.Total }}</p>
      <Pager id="pager-top" :page="data.Paging" :sizes="data.Sizes" />
      <ArticleList :items="data.Items" :requires-seq="data.RequiresSeq" />
      <Pager id="pager-bottom" :page="data.Paging" :sizes="data.Sizes" />
    </template>
    <div v-else class="empty">
      <Icon name="inbox" />
      <template v-if="data.Applied.length">
        <h2>{{ data.Applied.length === 1 && data.Status !== 'total' ? 'Нет статей с таким статусом' : 'Нет статей по заданным условиям' }}</h2>
        <a class="btn outline" :href="`/catalog?size=${data.Paging.Size}#articles`"><Icon name="library-big" />Показать все статьи</a>
      </template>
      <h2 v-else-if="data.Missing">Все ссылки в разделе «Недоступны без копии».</h2>
      <template v-else>
        <h2>В каталоге пока нет статей.</h2>
        <p v-if="caps.add">Добавьте ссылку<span v-if="caps.inbox"> или выберите её в разделе <a href="/inbox">«Найдено»</a></span>.</p>
      </template>
    </div>
  </section>
</template>
