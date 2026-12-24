<script setup lang="ts">
import { Button as AButton, Input as AInput, Space as ASpace } from "ant-design-vue";
import { formatGiB } from "../../shared/formatGiB";
import type { DesktopModel } from "../systems/useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  inspected, instanceError, dialogSection, p3Layers, instanceBusy, closePanel, p3Media, p3Devices, p3Files,
  p3Device, p3File, p3Preview, p3ExportNameValid, p3MediaLocked, runP3Media
} = view.model;
</script>

<template>
  <template v-if="inspected && p3Layers">
      <p v-if="(dialogSection === 'export' || dialogSection === 'incremental') && p3Layers.draft">请先合并或放弃草稿。</p>
      <div v-if="p3Media" class="instance-field" data-section="p3-media">
        <label>移动盘 <select v-model="p3Device" aria-label="Linux 移动盘" :disabled="p3MediaLocked" @change="p3Media === 'update' && runP3Media('files')">
          <option disabled value="">请选择移动盘</option>
          <option v-for="device in p3Devices" :key="device.id" :value="device.id">{{ device.label || device.id }} · {{ device.id }}</option>
        </select></label>
        <p v-if="!p3Devices.length && !instanceBusy && !instanceError" class="hint">未检测到移动盘，请插入后重新检测。</p>
        <template v-if="p3Media === 'export'">
          <label>导出文件名 <a-input v-model:value="p3File" aria-label="Linux 导出文件名" :disabled="p3MediaLocked" /></label>
          <p v-if="!p3ExportNameValid" class="hint">请以字母或数字开头，使用英文、数字、点、下划线或短横线，后缀为 .cloudos.qcow2。</p>
          <p class="hint">导出「{{ inspected.name }}」的已发布还原点 {{ p3Layers.hasV1 ? 'V0 + V1' : 'V0' }}（r{{ p3Layers.currentRevision }}），不包含工作层、草稿或个人盘。</p>
          <a-button type="primary" data-action="p3-export-confirm" :disabled="p3MediaLocked || !p3Device || !p3ExportNameValid" @click="runP3Media('confirm')">确认导出</a-button>
        </template>
        <template v-else>
          <label>更新文件 <select v-model="p3File" aria-label="Linux 更新文件" :disabled="p3MediaLocked || !p3Files.length">
            <option disabled value="">请选择便携包</option>
            <option v-for="file in p3Files" :key="file.name" :value="file.name">{{ file.name }}</option>
          </select></label>
          <p v-if="p3Device && !p3Files.length && !instanceBusy && !instanceError" class="hint">未找到便携映像，请检查移动盘根目录。</p>
          <a-button v-if="!p3Preview" data-action="p3-update-preview" :disabled="p3MediaLocked || !p3File" @click="runP3Media('preview')">预览增量更新</a-button>
          <template v-else>
            <p>源系统：{{ p3Preview.sourceSystem }} · V1 · {{ formatGiB(p3Preview.bytes) }}。将原地更新「{{ inspected.name }}」：r{{ p3Layers.currentRevision }} → V1 r{{ p3Preview.revision }}，保留 V0 和个人盘。</p>
            <p class="hint">清单 SHA-256：<code>{{ p3Preview.manifestSha256 }}</code></p>
            <a-button type="primary" data-action="p3-update-confirm" :disabled="p3MediaLocked" @click="runP3Media('confirm')">确认更新此实例</a-button>
          </template>
        </template>
        <p v-if="instanceBusy === 'p3-media'" role="status">正在处理，请勿拔盘或关机。</p>
        <a-space>
          <a-button size="small" :disabled="p3MediaLocked" @click="runP3Media(p3Media)">重新检测移动盘</a-button>
          <a-button size="small" :disabled="!!instanceBusy" @click="closePanel">取消</a-button>
        </a-space>
      </div>
  </template>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.instance-field { display: grid; gap: 6px; }
[data-section="p3-media"] { min-width: 0; padding: 12px; background: #fafcff; border: 1px solid #e6eaf0; border-radius: 8px; overflow-wrap: anywhere; }
[data-section="p3-media"] label { display: grid; gap: 4px; min-width: 0; }
[data-section="p3-media"] select { width: 100%; min-width: 0; min-height: 32px; border: 1px solid #d9d9d9; border-radius: 6px; font: inherit; }
</style>
