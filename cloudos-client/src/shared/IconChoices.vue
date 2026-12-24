<script setup lang="ts" generic="Choice extends string">
import type { Component } from "vue";
import { Radio as ARadio, RadioGroup as ARadioGroup } from "ant-design-vue";

defineProps<{
  label: string;
  disabled?: boolean;
  choices: { value: Choice; title: string; description: string; icon: Component; disabled?: boolean }[];
}>();
const selected = defineModel<Choice | "">({ required: true });
</script>

<template>
  <a-radio-group v-model:value="selected" :aria-label="label" class="icon-choices" :disabled="disabled">
    <a-radio v-for="choice in choices" :key="choice.value" class="icon-choice" :data-role="choice.value"
      :value="choice.value" :disabled="disabled || choice.disabled">
      <component :is="choice.icon" class="choice-icon" />
      <span><strong>{{ choice.title }}</strong><small>{{ choice.description }}</small></span>
    </a-radio>
  </a-radio-group>
</template>

<style scoped>
.icon-choices { display: grid; grid-template-columns: repeat(auto-fit, minmax(min(240px, 100%), 1fr)); gap: 12px; }
.icon-choice { display: flex; flex-direction: row-reverse; align-items: center; justify-content: space-between; gap: 8px; margin: 0; padding: 16px; border-radius: 10px; border: 1px solid #d9dfe9; }
.icon-choice:not(.ant-radio-wrapper-disabled):hover { border-color: #69b1ff; }
.icon-choice.ant-radio-wrapper-checked { border-color: #1677ff; background: #f0f7ff; }
.icon-choice:focus-within { outline: 2px solid #91caff; outline-offset: 2px; }
.icon-choice :deep(.ant-radio + span) { display: flex; align-items: center; gap: 12px; padding: 0; }
strong, small { display: block; }
strong { font-size: 16px; }
small { margin-top: 3px; color: #596579; font-size: 13px; }
.choice-icon { color: #1677ff; font-size: 28px; }
.ant-radio-wrapper-disabled .choice-icon { color: #a7b0bf; }
</style>
