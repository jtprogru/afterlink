<script setup lang="ts">
import { nextTick, ref, useId } from 'vue'
import { error } from './ui'

defineProps<{title:string; label?:string; primary?:boolean; icon?:string}>()
const emit=defineEmits<{open:[]}>()
const id=useId(), visible=ref(false), generation=ref(0), dialog=ref<HTMLDialogElement>(), trigger=ref<HTMLButtonElement>()
async function open(){
  if(dialog.value?.open) return
  error.value=''
  trigger.value?.focus({preventScroll:true})
  // Повторное открытие до события close не должно сохранить файл или подтверждение.
  emit('open')
  generation.value++
  visible.value=true
  await nextTick()
  dialog.value?.showModal()
}
function close(){dialog.value?.close()}
defineExpose({open,close})
</script>

<template>
  <button type="button" class="btn" :class="{primary}" :aria-label="label || title" aria-haspopup="dialog" ref="trigger" @click="open"><slot name="trigger"><Icon v-if="icon" :name="icon" />{{ label || title }}</slot></button>
  <dialog v-if="visible" :key="generation" ref="dialog" :aria-labelledby="id" @close="visible=!!dialog?.open">
    <div class="section"><h2 :id="id">{{ title }}</h2><button class="btn" type="button" aria-label="Закрыть" title="Закрыть" @click="close"><Icon name="x" /></button></div>
    <p v-if="error" role="alert">{{ error }}</p>
    <slot />
  </dialog>
</template>
