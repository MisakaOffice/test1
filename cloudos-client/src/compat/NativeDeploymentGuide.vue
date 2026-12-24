<script setup lang="ts">
import { Alert, Button, Modal } from "ant-design-vue";
import NativeLayoutPreview from "./NativeLayoutPreview.vue";
import type { CloudOSNativeRuntimeApi } from "../contracts/native-types";

defineProps<{ loadLayout: CloudOSNativeRuntimeApi["nativeLayout"] }>();
const emit = defineEmits<{ close: [] }>();
const capacities = [128, 256] as const;
</script>

<template>
  <Modal :open="true" title="单盘部署指南/容量预览" :width="720" :style="{ top: '5vh' }" @cancel="emit('close')">
    <section class="deployment-guide" aria-label="单盘部署指南">
      <Alert type="info" show-icon message="单盘部署使用同一块 SSD，不需要第二块目标盘。" description="本页无需选择镜像或登记终端；只读预览不会安装系统、写盘或创建数据盘。" />
      <ol>
        <li><strong>首次安装：</strong>请终端运维通过受信任的运维介质和已有维护账号，核对备份与专用空白 SSD，再确认安装和登记。不要用旧版整盘物化代替单盘安装。</li>
        <li><strong>从 U 盘导入：</strong>选择「添加镜像」→「U 盘 / 移动硬盘」，核对 QCOW2 文件并确认导入。U 盘是镜像来源，不是目标盘。</li>
        <li><strong>首次准备：</strong>在已登记的终端打开镜像卡上的「单盘原生桌面」，选择版本和角色，在本机确认「准备原生桌面」。若等待 WinPE 核验，请联系终端运维完成可信交接，然后点「刷新状态（只读）」。</li>
      </ol>
      <p><strong>没有 D: 也能启动已就绪的 C:。</strong> 个人盘默认不创建；只有本机已绑定的用户可以手动创建。</p>
      <NativeLayoutPreview :capacities="capacities" :load-layout="loadLayout" />
    </section>
    <template #footer><Button data-action="close-native-deployment-guide" @click="emit('close')">关闭指南</Button></template>
  </Modal>
</template>

<style scoped>
.deployment-guide {
  display: grid;
  gap: 12px;
  max-height: calc(90vh - 116px);
  overflow-y: auto;
  padding: 1px 4px 1px 1px;
}

ol, p {
  margin: 0;
}

li + li {
  margin-top: 6px;
}
</style>
