<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { GIB, isRecord, isByteCount, hasText, isUniqueList, requestMaintenance, maintenanceError } from "./maintenance";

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
  <section class="maintenance-form" :aria-busy="busy"><h2>将本机系统导出到移动盘</h2>
    <p>只采集所选系统卷，包括其中的用户文件，不复制其他分区，不格式化移动盘。</p>
    <label>源系统<select v-model="sourceId" :disabled="busy || done"><option disabled value="">请选择系统</option><option v-for="row in systems" :key="row.id" :value="row.id" :disabled="!row.canExport">{{ row.label || row.kind }} · {{ row.device }} · {{ row.reason || row.filesystem }}</option></select></label>
    <label>目标移动盘<select v-model="targetId" :disabled="busy || done"><option disabled value="">请选择目标卷</option><option v-for="row in targets" :key="row.id" :value="row.id" :disabled="!row.canExport || row.disk === source?.disk">{{ row.label }} · {{ row.device }} · {{ (row.sizeBytes/GIB).toFixed(1) }} GiB · {{ row.reason || row.filesystem }}</option></select></label>
    <label>映像文件名<input v-model="name" placeholder="例如 classroom-win10" maxlength="128" :disabled="busy || done" /></label>
    <button type="button" :disabled="!allowed" @click="capture">确认导出到所选移动盘</button><p role="status">{{ info }}</p>
    <button v-if="!done" type="button" :disabled="busy" @click="refresh">重新检测</button><button type="button" :disabled="busy" @click="emit('close')">返回选单</button></section>
</template>
