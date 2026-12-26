<script setup lang="ts">
import { computed,ref } from 'vue'
import { href, go, type Paging } from './ui'
const props=withDefaults(defineProps<{page:Paging;sizes?:number[];param?:string;generation?:string;base?:string}>(),{param:'page'})
const last=computed(()=>props.page.Total==null ? 0 : Math.ceil(props.page.Total/props.page.Size))
const numbers=computed(()=>Array.from(new Set([1,props.page.Page-1,props.page.Page,props.page.Page+1,last.value])).filter(n=>n>0&&n<=last.value))
const jump=ref<number>()
const size=ref(props.page.Size)
function link(n:number){return href({[props.param]:n,...(props.generation?{generation:props.generation}:{})},props.base)}
</script>
<template>
  <nav v-if="page.Page>1 || page.HasNext || (sizes && page.Total && page.Total>sizes[0])" class="pager row" aria-label="Страницы">
    <a v-if="page.Page>1" class="btn" :href="link(page.Page-1)" rel="prev"><Icon name="chevron-left" />Назад</a>
    <template v-for="n in numbers" :key="n">
      <a class="btn number" :aria-current="n===page.Page?'page':undefined" :aria-label="`Страница ${n}`" :href="link(n)">{{ n }}</a>
    </template>
    <span :class="{small:last}" aria-current="page">{{ page.Page }}{{ last ? ' из '+last : '' }}</span>
    <a v-if="page.HasNext" class="btn" :href="link(page.Page+1)" rel="next">Далее<Icon name="chevron-right" /></a>
    <form v-if="sizes" class="row page-size" @submit.prevent="go(href({size, page:null}, base))">
      <label class="row">На странице
        <select name="size" v-model.number="size">
          <option v-for="n in sizes" :key="n" :value="n">{{ n }}</option>
        </select>
      </label>
      <button class="btn outline" type="submit" aria-label="Применить размер страницы"><Icon name="check" /></button>
    </form>
    <form v-else-if="last" class="row jump" @submit.prevent="jump && go(link(jump))">
      <input :name="param" v-model.number="jump" type="number" required min="1" :max="last" aria-label="Номер страницы">
      <button class="btn" type="submit"><Icon name="arrow-right" />Перейти</button>
    </form>
  </nav>
</template>
<style scoped>
[aria-current=page]{color:var(--accent);font-weight:600}
.small{display:none}
@media (max-width:760px){.small{display:inline}.number{display:none}.pager{gap:4px}}
</style>
