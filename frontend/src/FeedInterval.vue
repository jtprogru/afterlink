<script setup lang="ts">
defineProps<{ minutes?: number }>()
</script>

<template>
  <label class="field">Интервал, мин
    <input name="interval_minutes" type="number" min="5" max="1440" :value="minutes ?? 30" required />
  </label>
</template>
