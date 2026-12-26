<script setup lang="ts">
import icons from '../../internal/web/static/assets/icons.svg?url'
defineProps<{name:string}>()
</script>
<template><svg class="icon" aria-hidden="true" viewBox="0 0 24 24"><use :href="`${icons}#i-${name}`" /></svg></template>
