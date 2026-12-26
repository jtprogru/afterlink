<script setup lang="ts">
const view=defineModel<string>({required:true})
const options=[['compact','Компактно','align-justify'],['list','Расширенный список','list'],['grid','Плитки','layout-grid']]
</script>
<template>
  <fieldset class="views"><legend class="sr">Вид списка</legend>
    <label v-for="[value,label,icon] in options" :key="value" :title="label">
      <input type="radio" name="view" :id="value" v-model="view" :value="value" :aria-label="label"><Icon :name="icon" />
    </label>
  </fieldset>
</template>
