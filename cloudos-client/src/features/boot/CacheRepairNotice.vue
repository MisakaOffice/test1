<script setup lang="ts">
import { ref } from "vue";
import { Alert as AAlert, Button as AButton } from "ant-design-vue";
import { isRecord } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";

const phase = ref<"idle" | "submitting" | "submitted" | "failed">("idle");
const message = ref("");

async function repair(): Promise<void> {
  if (phase.value === "submitting" || phase.value === "submitted") return;
  phase.value = "submitting";
  message.value = "";
  try {
    const data = await requestMaintenance("pool-cache-repair");
    if (!isRecord(data) || data.status !== "reboot-requested") throw new Error("未收到磁盘修复的重启回执。");
    phase.value = "submitted";
  } catch (cause) {
    phase.value = "failed";
    message.value = maintenanceError(cause);
  }
}
</script>

<template>
  <section class="cache-repair" data-section="cache-repair">
    <a-alert v-if="phase === 'submitted'" type="info" show-icon message="正在重启进入 Windows 修复磁盘。修复完成后请在 Windows 中正常关机，再开机回到 CloudOS。" />
    <a-alert v-else type="warning" show-icon message="Windows 上次未正常关机，系统存储分区需要修复"
      description="CloudOS 已以只读方式保护系统存储分区，暂时无法列出系统。点击「修复磁盘」将启动一次上次运行的 Windows 来回放磁盘日志，请勿断电。" />
    <a-alert v-if="phase === 'failed'" type="error" show-icon :message="message" />
    <div v-if="phase !== 'submitted'"><a-button type="primary" data-action="cache-repair" :loading="phase === 'submitting'" @click="repair">修复磁盘</a-button></div>
  </section>
</template>

<style scoped>
.cache-repair { display: grid; gap: 0.75rem; }
</style>
