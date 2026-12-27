<script setup lang="ts">
import { computed, onMounted, ref, watchEffect, type Component } from 'vue'
import { caps, busy, loading, message, error, route, screen, screenKey, preference, theme, start, submit, follow, refresh } from './ui'
import Brand from './Brand.vue'
import Dashboard from './Dashboard.vue'
import Catalog from './Catalog.vue'
import Collection from './Collection.vue'
import Article from './Article.vue'
import Reader from './Reader.vue'
import Search from './Search.vue'
import Fragment from './Fragment.vue'
import Inbox from './Inbox.vue'
import Sources from './Sources.vue'
import DirectFeeds from './DirectFeeds.vue'
import Processing from './Processing.vue'
import fontLicense from '../../internal/web/static/assets/fonts/OFL.txt?url'
import iconLicense from '../../internal/web/static/assets/Lucide-LICENSE.txt?url'

const components:Record<string,Component>={dashboard:Dashboard,catalog:Catalog,collection:Collection,article:Article,reader:Reader,search:Search,fragment:Fragment,inbox:Inbox,sources:Sources,direct_feeds:DirectFeeds,processing:Processing}
const section=computed(()=>{
  const root=route.value.split(/[?#]/)[0].split('/')[1]
  return root==='articles'?'/catalog':'/'+root
})
const nav=computed(()=>[
  ['Библиотека','/','Обзор','layout-dashboard'],['','/catalog','Каталог','library-big'],['','/collection','Подборка','book-marked'],['','/search','По тексту','search'],
  ...(caps.inbox?[['Ленты','/inbox','Найдено','inbox']]:[]),
  ...(caps.sources||caps.directFeeds?[[caps.inbox?'':'Ленты','/sources',caps.directFeeds?'Подписки':'Источники',caps.directFeeds?'rss':'globe']]:[]),
  ...(caps.processing?[['Система','/processing','Обработка','activity']]:[]),
])
const expanded=ref(preference('sidebar')!=='hidden')
const search=ref<HTMLInputElement>()
const shortcut=navigator.platform.startsWith('Mac')?'⌘ K':'Ctrl K'
const modes:Record<string,{next:string; icon:string; label:string}>={
  auto:{next:'light',icon:'monitor',label:'Тема: системная. Переключить на светлую'},
  light:{next:'dark',icon:'sun',label:'Тема: светлая. Переключить на тёмную'},
  dark:{next:'auto',icon:'moon',label:'Тема: тёмная. Переключить на системную'},
}
function changeTheme(){
  theme.value=modes[theme.value].next
  document.cookie=`theme=${theme.value}; Max-Age=31536000; Path=/; SameSite=Strict`
}
watchEffect(()=>{
  document.documentElement.dataset.theme=theme.value
  document.documentElement.classList.toggle('collapsed',!expanded.value)
  document.body.dataset.page=screen.value.screen||''
})
onMounted(()=>{
  document.addEventListener('keydown',e=>{
    if((e.ctrlKey||e.metaKey) && e.code==='KeyK' && !document.querySelector('dialog[open],:popover-open')){e.preventDefault();search.value?.focus()}
  })
  document.addEventListener('click',follow)
  document.addEventListener('submit',submit)
  start()
})
</script>
<template>
  <a class="skip" href="#main">К содержимому</a>
  <aside id="sidebar">
    <Brand />
    <nav aria-label="Разделы">
      <template v-for="[group,path,name,icon] in nav" :key="path">
        <small v-if="group">{{ group }}</small>
        <a :href="path" :aria-current="section===path?'page':undefined"><Icon :name="icon"/>{{ name }}</a>
      </template>
    </nav>
    <div class="below"><Modal title="Справка">
      <template #trigger><Icon name="circle-help"/>Справка</template>
      <p>Верхний поиск ищет по названию и автору. Для поиска внутри сохранённых статей откройте «По тексту».</p>
      <p v-if="caps.add">«Добавить статью» сохраняет ссылку без загрузки. <template v-if="caps.processing">Чтобы скачать статью, откройте её карточку и выберите «Обработать».</template></p>
      <p>В «Подборку» попадают статьи с локальными копиями HTML и Markdown.</p>
      <p class="hint">Шрифт <a :href="fontLicense" target="_blank" rel="noopener">Onest</a> · Значки <a :href="iconLicense" target="_blank" rel="noopener">Lucide</a></p>
    </Modal></div>
  </aside>
  <div class="layout">
    <header class="topbar"><div class="wrap row">
      <Brand v-if="!expanded" />
      <button class="btn" data-action="nav" aria-controls="sidebar" :aria-expanded="expanded" aria-label="Скрыть или показать меню" @click="expanded=!expanded;preference('sidebar',expanded?'visible':'hidden')"><Icon name="panel-left"/></button>
      <form class="global" action="/catalog" method="get" role="search" aria-label="По названию и автору">
        <button type="submit" class="btn" aria-label="Найти в каталоге"><Icon name="search"/></button>
        <input ref="search" type="search" name="q" aria-label="Поиск по названию или автору" placeholder="Поиск по библиотеке" autocomplete="off" spellcheck="false">
        <kbd>{{ shortcut }}</kbd>
      </form>
      <div class="grow"></div>
      <button id="theme" class="btn" :aria-label="modes[theme].label" :title="modes[theme].label" @click="changeTheme"><Icon :name="modes[theme].icon"/></button>
      <template v-if="caps.add"><i class="divider"></i>
        <Modal title="Добавить статью" primary>
          <template #trigger><Icon name="plus"/><span class="add-label">Добавить статью</span></template>
          <form method="post" action="/articles" class="stack link-form" aria-label="Добавление статьи">
            <p class="hint" id="link-help">Укажите прямую HTTPS-ссылку на публикацию. Сохранится ссылка. Получится ли извлечь текст, узнаем при обработке.<template v-if="caps.processing"> При включённом расписании ссылку может подобрать следующая партия.</template></p>
            <label class="field" for="article-url">Ссылка на статью<input id="article-url" type="url" name="url" aria-describedby="link-help" autocomplete="off" required autofocus placeholder="https://…" autocorrect="off" autocapitalize="none" spellcheck="false"></label>
            <footer class="row"><button class="btn primary" :disabled="busy" type="submit"><Icon name="plus"/>Добавить</button></footer>
          </form>
        </Modal>
      </template>
    </div></header>
    <main id="main" class="wrap" tabindex="-1" :aria-busy="busy || loading">
      <p v-if="caps.readOnly" class="badge blue">Только чтение</p>
      <p v-if="caps.simulated" class="hint">Тестовая библиотека · Ответы лент имитируются.</p>
      <p v-if="message" role="status" class="panel padded">{{ message }}</p>
      <h1 v-if="error && !screen.screen">Не удалось открыть страницу</h1>
      <div v-if="error" class="panel padded ui-error" role="alert">{{ error }} <button class="btn" @click="refresh" :disabled="busy"><Icon name="refresh-cw"/>Обновить</button></div>
      <p v-if="loading && !screen.screen" role="status">Загрузка…</p>
      <component v-if="screen.screen" :is="components[screen.screen]" :key="screenKey" :data="screen.data" />
    </main>
  </div>
</template>
<style>
main:focus{outline:none}
/* WebKit иначе сдвигает кнопку между нажатием и отпусканием после вставки сообщения. */
html:has(.feed-list){overflow-anchor:none}
.ui-error{margin-bottom:1rem}
html:has(dialog[open]) .ui-error{display:none}
dialog::backdrop{overscroll-behavior:contain;overflow:hidden}
dialog[open]{overflow:auto;max-width:94vw;overflow-wrap:anywhere}
dialog .section>h2{min-width:0;flex:1}
@media (max-width:960px){aside .below{display:block;position:absolute;top:8px;right:10px;padding:0;border:none}}
@media (max-width:760px){.topbar .add-label{display:none}}
</style>
