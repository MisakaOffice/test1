<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Button as AButton, Card as ACard, Space as ASpace, TypographyText as ATypographyText, TypographyTitle as ATypographyTitle } from "ant-design-vue";
import { ArrowLeftOutlined, ExportOutlined, ReloadOutlined } from "@ant-design/icons-vue";
import { GIB, isRecord, isByteCount, hasText, isUniqueList } from "../../contracts/maintenance";
import { requestMaintenance, maintenanceError } from "../../adapters/maintenance";

const emit = defineEmits<{ close: [] }>();
const props = defineProps<{ canExport: boolean }>();
type Item = { id: string; kind?: string; device: string; disk: string; filesystem: string; sizeBytes: number; label: string; canExport: boolean; reason?: string };
function item(value: unknown): value is Item {
  return isRecord(value) && hasText(value.id) && hasText(value.disk) && hasText(value.device) && typeof value.label === "string" &&
    hasText(value.filesystem) && isByteCount(value.sizeBytes) && typeof value.canExport === "boolean";
}
const systems = ref<Item[]>([]), targets = ref<Item[]>([]), sourceId = ref(""), targetId = ref(""), name = ref("");
const busy = ref(false), info = ref(""), done = ref(false);
const source = computed(() => systems.value.find(x => x.id === sourceId.value));
const target = computed(() => targets.value.find(x => x.id === targetId.value));
const allowed = computed(() => props.canExport && !busy.value && !done.value && source.value?.canExport && target.value?.canExport && source.value.disk !== target.value.disk && /^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$/.test(name.value));
async function refresh() {
  if (busy.value) return;
  busy.value = true; sourceId.value = targetId.value = info.value = ""; systems.value = []; targets.value = [];
  try {
    const data = await requestMaintenance("capture-list");
    if (!isRecord(data) || !isUniqueList(data.systems, item, x => x.id) || !isUniqueList(data.targets, item, x => x.id)) throw new Error("未收到有效的磁盘清单。");
    systems.value = data.systems; targets.value = data.targets;
    if (!systems.value.length || !targets.value.length) info.value = "没有找到系统或可用的移动盘。请检查连接后重新检测。";
  } catch (err) { info.value = maintenanceError(err); } finally { busy.value = false; }
}
async function capture() {
  if (!allowed.value) return;
  busy.value = true; info.value = "正在采集并校验，请不要拔出移动盘。";
  try {
    const data = await requestMaintenance("capture-export", {sourceId: sourceId.value, targetId: targetId.value, name: name.value});
    if (!isRecord(data) || !hasText(data.name) || data.sourceId !== sourceId.value || data.targetId !== targetId.value || !isRecord(data.manifest)) throw new Error("未收到匹配的映像包回执。");
    done.value = true; info.value = `已导出 ${data.name}。已校验便携包，尚未在目标机验证启动。`;
  } catch (err) { info.value = maintenanceError(err); } finally { busy.value = false; }
}
onMounted(refresh);
</script>
<template>
  <section class="maintenance-form live-capture" :aria-busy="busy">
    <a-space direction="vertical" :size="16" class="live-capture-stack">
      <a-typography-title :level="4" class="live-capture-title">将本机系统导出到移动盘</a-typography-title>
      <a-typography-text type="secondary">只采集所选系统卷，包括其中的用户文件，不复制其他分区，不格式化移动盘。</a-typography-text>
      <a-card size="small" title="采集设置" class="live-capture-card">
        <a-space direction="vertical" :size="12" class="live-capture-stack">
          <label class="live-capture-field">
            <span class="live-capture-label">源系统</span>
            <select class="live-capture-select" v-model="sourceId" :disabled="busy || done">
              <option disabled value="">请选择系统</option>
              <option v-for="row in systems" :key="row.id" :value="row.id" :disabled="!row.canExport">{{ row.label || row.kind }} · {{ row.device }} · {{ row.reason || row.filesystem }}</option>
            </select>
          </label>
          <label class="live-capture-field">
            <span class="live-capture-label">目标移动盘</span>
            <select class="live-capture-select" v-model="targetId" :disabled="busy || done">
              <option disabled value="">请选择目标卷</option>
              <option v-for="row in targets" :key="row.id" :value="row.id" :disabled="!row.canExport || row.disk === source?.disk">{{ row.label }} · {{ row.device }} · {{ (row.sizeBytes/GIB).toFixed(1) }} GiB · {{ row.reason || row.filesystem }}</option>
            </select>
          </label>
          <label class="live-capture-field">
            <span class="live-capture-label">映像文件名</span>
            <input class="live-capture-input" v-model="name" placeholder="例如 classroom-win10" maxlength="128" :disabled="busy || done" />
          </label>
          <div>
            <a-button type="primary" :disabled="!allowed" @click="capture">
              <template #icon><ExportOutlined /></template>
              确认导出到所选移动盘
            </a-button>
          </div>
        </a-space>
      </a-card>
      <a-typography-text :type="done ? 'success' : 'secondary'" role="status">{{ info }}</a-typography-text>
      <a-space wrap>
        <a-button v-if="!done" :disabled="busy" @click="refresh">
          <template #icon><ReloadOutlined /></template>
          重新检测
        </a-button>
        <a-button :disabled="busy" @click="emit('close')">
          <template #icon><ArrowLeftOutlined /></template>
          返回选单
        </a-button>
      </a-space>
    </a-space>
  </section>
</template>

<style scoped>
.live-capture { min-width: 0; }
.live-capture-stack { display: flex; width: 100%; }
.live-capture-title { margin: 0 !important; }
.live-capture-card { width: 100%; background: #fff; border-radius: 8px; }
.live-capture-field { display: grid; gap: 6px; }
.live-capture-label { color: rgba(0, 0, 0, 0.88); font-size: 14px; }
.live-capture-input, .live-capture-select {
  box-sizing: border-box; width: 100%; min-height: 32px; padding: 4px 11px;
  border: 1px solid #d9d9d9; border-radius: 6px; background: #fff; color: rgba(0, 0, 0, 0.88);
  font: inherit; line-height: 1.5715; transition: border-color 0.2s, box-shadow 0.2s;
}
.live-capture-input:hover, .live-capture-select:hover { border-color: #4096ff; }
.live-capture-input:focus-visible, .live-capture-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.live-capture-input:disabled, .live-capture-select:disabled { color: rgba(0, 0, 0, 0.25); background: rgba(0, 0, 0, 0.04); cursor: not-allowed; }
</style>
