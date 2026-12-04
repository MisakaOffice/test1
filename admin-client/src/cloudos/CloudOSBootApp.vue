<script setup lang="ts">
import SimpleDesktop from "./SimpleDesktop.vue";
import { getCloudOSRuntime } from "./runtime";

const runtime = getCloudOSRuntime();
</script>

<template>
  <SimpleDesktop :runtime="runtime" />
</template>
