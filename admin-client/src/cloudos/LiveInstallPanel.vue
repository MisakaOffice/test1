<script setup lang="ts">
import { computed, ref, shallowRef, watch } from "vue";
import { formatPortableSize } from "./portable-types";
import { hasText, isByteCount, isRecord, maintenanceError, requestMaintenance } from "./maintenance";
import type { MaintenanceDisk } from "./maintenance";

const props = defineProps<{ disks: MaintenanceDisk[]; canApply: boolean }>();
const emit = defineEmits<{ close: [] }>();
const reserveTail = ref(0);
const tailArgs = () => reserveTail.value ? { reserveTailGiB: reserveTail.value } : {};
watch(reserveTail, () => resetPreview());

interface Partition {
  number: number;
  role: string;
  filesystem: string;
  sizeBytes: number;
}

interface InstallPreview {
  confirmation: string;
  partitions: Partition[];
  existingPartitions?: unknown[];
  partitionTable?: string;
}

const roles: Record<string, string> = { esp: "EFI 系统分区", msr: "MSR 保留分区", cloudos: "CloudOS", wincache: "WINCACHE · 系统映像存储" };
const selection = ref("");
const disk = computed(() => props.disks.find(({ id }) => id === selection.value));
const preview = shallowRef<InstallPreview>();
const acknowledged = ref(false);
const busy = ref<"preview" | "apply">();
const error = ref("");
const receipt = ref<{ disk: string; bootRegistration: string }>();
const canApply = computed(() => props.canApply && !!disk.value && !!preview.value && acknowledged.value && !busy.value && !receipt.value);

function resetPreview(): void {
  preview.value = undefined;
  acknowledged.value = false;
  error.value = "";
}

watch(disk, resetPreview, { flush: "sync" });

function isPartition(value: unknown): value is Partition {
  return isRecord(value) && isByteCount(value.number) && value.number > 0 && hasText(value.role) &&
    typeof value.filesystem === "string" && isByteCount(value.sizeBytes) && value.sizeBytes > 0;
}

function describeExisting(value: unknown): string {
  if (typeof value === "string") return value;
  if (!isRecord(value)) return "分区信息无法显示";
  const name = [value.device, value.path, value.name, value.label].find(hasText) || (isByteCount(value.number) ? `P${value.number}` : "现有分区");
  return [name, value.filesystem, isByteCount(value.sizeBytes) ? formatPortableSize(value.sizeBytes) : undefined].filter(hasText).join(" · ");
}

async function inspect(): Promise<void> {
  const target = disk.value;
  if (!target || busy.value || receipt.value) return;
  resetPreview();
  busy.value = "preview";
  try {
    const data = await requestMaintenance("install-preview", { disk: target.id, ...tailArgs() });
    if (disk.value !== target) return;
    if (!isRecord(data) || data.targetDisk !== target.id || !hasText(data.confirmation) || !isRecord(data.plan) ||
      data.plan.totalBytes !== target.sizeBytes || !Array.isArray(data.plan.partitions) || data.plan.partitions.length !== 4 ||
      !data.plan.partitions.every(isPartition) || data.plan.partitions.some((partition, index) =>
        partition.number !== index + 1 || partition.role !== Object.keys(roles)[index]) ||
      (data.existingPartitions != null && !Array.isArray(data.existingPartitions))) {
      throw new Error("无法核实目标硬盘或分区预览。请重新检测设备后再试。");
    }
    preview.value = {
      confirmation: data.confirmation,
      partitions: data.plan.partitions,
      existingPartitions: data.existingPartitions === null ? [] : data.existingPartitions,
      partitionTable: hasText(data.partitionTable) ? data.partitionTable : undefined
    };
  } catch (cause) {
    error.value = maintenanceError(cause);
  } finally {
    busy.value = undefined;
  }
}

async function install(): Promise<void> {
  const target = disk.value;
  const current = preview.value;
  if (!canApply.value || !target || !current) return;
  resetPreview();
  busy.value = "apply";
  try {
    const data = await requestMaintenance("install-apply", { disk: target.id, confirmation: current.confirmation, ...tailArgs() });
    if (!isRecord(data) || data.layout !== "installed" || !isRecord(data.identity) ||
      ![data.identity.diskGuid, data.identity.espPartuuid, data.identity.cloudPartuuid, data.identity.cachePartuuid, data.cloudLoader].every(hasText) ||
      !hasText(data.bootRegistration)) {
      throw new Error("未收到可核实的安装回执。");
    }
    receipt.value = { disk: target.id, bootRegistration: data.bootRegistration };
  } catch (cause) {
    error.value = `未确认安装完成：${maintenanceError(cause)} 请重新检测，并核实目标盘状态后再操作。`;
  } finally {
    busy.value = undefined;
  }
}
</script>

<template>
  <section class="maintenance-form" aria-labelledby="live-install-title" :aria-busy="!!busy">
    <h2 id="live-install-title">把 CloudOS 安装到硬盘</h2>
    <p class="maintenance-warning">安装将清空所选硬盘，不会保留原分区或建立双系统。要保留旧系统，请返回并先导出、校验。</p>
    <template v-if="!receipt">
      <label>盘尾预留空间（GiB，0 表示不预留）<input type="number" min="0" step="1" v-model.number="reserveTail" :disabled="!!busy" /></label>
      <label class="maintenance-form">
        目标物理硬盘
        <select v-model="selection" aria-label="目标硬盘" :disabled="!!busy">
          <option value="" disabled>请选择硬盘</option>
          <option v-for="item in disks" :key="item.id" :value="item.id">
            {{ item.model || "未知型号" }} · {{ formatPortableSize(item.sizeBytes) }} · {{ item.id }} · 序列号末四位：{{ item.serial.slice(-4) || "未知" }}
          </option>
        </select>
      </label>
      <p v-if="!disks.length">没有符合条件的内置磁盘。仅列出可写、不可热插拔且可识别为 NVMe、SATA、ATA 或 SAS 的磁盘；VMware 测试建议使用 NVMe 控制器。</p>
      <dl v-if="disk" class="maintenance-details">
        <dt>型号</dt><dd>{{ disk.model || "未知" }}</dd>
        <dt>设备</dt><dd><code>{{ disk.id }}</code></dd>
        <dt>容量</dt><dd>{{ formatPortableSize(disk.sizeBytes) }}</dd>
        <dt>序列号末四位</dt><dd>{{ disk.serial.slice(-4) || "未知" }}</dd>
      </dl>
      <div class="maintenance-actions">
        <button type="button" data-action="install-preview" :disabled="!disk || !!busy" @click="inspect">检查硬盘并预览分区</button>
      </div>
      <fieldset v-if="preview">
        <legend>清盘影响与安装布局</legend>
        <p>现有分区{{ preview.partitionTable ? `（${preview.partitionTable}）` : '' }}：</p>
        <p v-if="preview.existingPartitions === undefined">运行时未列出原分区；请核实目标硬盘。</p>
        <p v-else-if="!preview.existingPartitions.length">未发现现有分区。</p>
        <ul v-else>
          <li v-for="(partition, index) in preview.existingPartitions" :key="index">{{ describeExisting(partition) }}</li>
        </ul>
        <p>会建立以下 GPT 分区：</p>
        <ul>
          <li v-for="partition in preview.partitions" :key="partition.number">
            P{{ partition.number }} · {{ roles[partition.role] }} · {{ formatPortableSize(partition.sizeBytes) }}{{ partition.filesystem ? ` · ${partition.filesystem}` : "" }}
          </li>
        </ul>
        <label v-if="props.canApply" class="maintenance-option">
          <input v-model="acknowledged" type="checkbox" aria-label="确认清空所选硬盘" :disabled="!!busy" />
          我确认清空 {{ disk?.id }} 上的全部分区和数据。
        </label>
        <p v-else>当前运行时仅支持预览，不可安装。</p>
        <button v-if="props.canApply" class="maintenance-primary" type="button" data-action="install-apply" :disabled="!canApply" @click="install">清空所选硬盘并安装</button>
      </fieldset>
    </template>
    <p v-if="busy" role="status">{{ busy === "preview" ? "正在核对硬盘和安装源…" : "正在安装并等待读回结果，请勿拔盘、关机或重复操作。" }}</p>
    <p v-if="error" role="alert">{{ error }}</p>
    <div v-if="receipt" data-install-receipt role="status">
      <p>已写入 {{ receipt.disk }}。未验证硬盘首次启动。</p>
      <p v-if="receipt.bootRegistration === 'unconfigured'">尚未登记固件启动项，不代表可直接从硬盘启动。</p>
      <p v-else>固件登记状态：{{ receipt.bootRegistration }}</p>
    </div>
    <div class="maintenance-actions">
      <button type="button" data-action="maintenance-back" :disabled="!!busy" @click="emit('close')">返回 Live 首页</button>
    </div>
  </section>
</template>
