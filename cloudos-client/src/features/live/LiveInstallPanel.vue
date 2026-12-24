<script setup lang="ts">
import { computed, ref, shallowRef, watch } from "vue";
import { Alert as AAlert, Button as AButton, Card as ACard, Checkbox as ACheckbox, Space as ASpace, Tag as ATag, TypographyText as ATypographyText, TypographyTitle as ATypographyTitle } from "ant-design-vue";
import { ArrowLeftOutlined, SearchOutlined, WarningOutlined } from "@ant-design/icons-vue";
import { formatPortableSize } from "../../adapters/confirmation-text";
import { hasText, isByteCount, isRecord } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
import type { MaintenanceDisk } from "../../contracts/maintenance";

const props = defineProps<{ disks: MaintenanceDisk[]; canApply: boolean }>();
const emit = defineEmits<{ close: [] }>();
const reserveTail = ref(0);
const cloudSize = ref(12);
const tailArgs = () => ({ ...(reserveTail.value ? { reserveTailGiB: reserveTail.value } : {}), ...(cloudSize.value !== 12 ? { cloudGiB: cloudSize.value } : {}) });
watch([reserveTail, cloudSize], () => resetPreview());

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

const roles: Record<string, string> = { esp: "EFI 系统分区", msr: "MSR 保留分区", cloudos: "CloudOS 根系统与 Linux 发行版", wincache: "WINCACHE · Windows 映像与共享空间" };
const selection = ref("");
const disk = computed(() => props.disks.find(({ id }) => id === selection.value));
const preview = shallowRef<InstallPreview>();
const linuxReserveGiB = 12;
const plannedP3GiB = computed(() => (preview.value?.partitions[2].sizeBytes ?? 0) / 1024 ** 3);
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
      data.plan.partitions[2].sizeBytes !== cloudSize.value * 1024 ** 3 ||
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
  <section class="maintenance-form live-install" aria-labelledby="live-install-title" :aria-busy="!!busy">
    <a-space direction="vertical" :size="16" class="live-install-stack">
      <a-typography-title id="live-install-title" :level="4" class="live-install-title">把 CloudOS 安装到硬盘</a-typography-title>
      <div class="live-install-warning">
        <WarningOutlined class="live-install-warning-icon" />
        <span>安装将清空所选硬盘，不会保留原分区或建立双系统。要保留旧系统，请返回并先导出、校验。</span>
      </div>

      <template v-if="!receipt">
        <a-card size="small" title="目标硬盘" class="live-install-card">
          <a-space direction="vertical" :size="12" class="live-install-stack">
            <label class="live-install-field">
              <span class="live-install-label">盘尾预留空间（GiB，0 表示不预留）</span>
              <input class="live-install-input" type="number" min="0" step="1" v-model.number="reserveTail" :disabled="!!busy" />
            </label>
            <label>
              <span class="live-install-label">P3 容量：CloudOS 根系统与 Linux 发行版（GiB）</span>
              <input class="live-install-input" type="number" min="12" step="1" v-model.number="cloudSize" :disabled="!!busy" data-field="cloud-gib" />
              <span>Linux 发行版共用 P3，不存放在 P4。12 GiB 仅适合安装 CloudOS；单个 Ubuntu 示例建议至少 24 GiB。安装多个发行版时，请按展开后的总大小预留空间，而非按下载包大小计算。</span>
            </label>
            <label class="live-install-field">
              <span class="live-install-label">目标物理硬盘</span>
              <select class="live-install-select" v-model="selection" aria-label="目标硬盘" :disabled="!!busy">
                <option value="" disabled>请选择硬盘</option>
                <option v-for="item in disks" :key="item.id" :value="item.id">
                  {{ item.model || "未知型号" }} · {{ formatPortableSize(item.sizeBytes) }} · {{ item.id }} · 序列号末四位：{{ item.serial.slice(-4) || "未知" }}
                </option>
              </select>
            </label>
            <a-typography-text v-if="!disks.length" type="secondary">没有符合条件的内置磁盘。仅列出可写、不可热插拔且可识别为 NVMe、SATA、ATA 或 SAS 的磁盘；VMware 测试建议使用 NVMe 控制器。</a-typography-text>
            <dl v-if="disk" class="live-install-details">
              <dt>型号</dt><dd>{{ disk.model || "未知" }}</dd>
              <dt>设备</dt><dd><a-typography-text code>{{ disk.id }}</a-typography-text></dd>
              <dt>容量</dt><dd>{{ formatPortableSize(disk.sizeBytes) }}</dd>
              <dt>序列号末四位</dt><dd>{{ disk.serial.slice(-4) || "未知" }}</dd>
            </dl>
            <div>
              <a-button data-action="install-preview" :disabled="!disk || !!busy" :loading="busy === 'preview'" @click="inspect">
                <template #icon><SearchOutlined /></template>
                检查硬盘并预览分区
              </a-button>
            </div>
          </a-space>
        </a-card>

        <a-card v-if="preview" size="small" title="清盘影响与安装布局" class="live-install-card">
          <a-space direction="vertical" :size="12" class="live-install-stack">
            <a-typography-text strong>现有分区{{ preview.partitionTable ? `（${preview.partitionTable}）` : '' }}：</a-typography-text>
            <a-typography-text v-if="preview.existingPartitions === undefined" type="secondary">运行时未列出原分区；请核实目标硬盘。</a-typography-text>
            <a-typography-text v-else-if="!preview.existingPartitions.length" type="secondary">未发现现有分区。</a-typography-text>
            <ul v-else class="live-install-list">
              <li v-for="(partition, index) in preview.existingPartitions" :key="index">{{ describeExisting(partition) }}</li>
            </ul>
            <a-typography-text strong>会建立以下 GPT 分区：</a-typography-text>
            <ul class="live-install-list">
              <li v-for="partition in preview.partitions" :key="partition.number">
                <a-tag color="blue">P{{ partition.number }}</a-tag>
                {{ roles[partition.role] }} · {{ formatPortableSize(partition.sizeBytes) }}{{ partition.filesystem ? ` · ${partition.filesystem}` : "" }}
              </li>
            </ul>
            <div data-linux-budget>
              <strong>Linux 容量预算：</strong>P3 共 {{ plannedP3GiB }} GiB，扣除 {{ linuxReserveGiB }} GiB 安全余量后，理论上限 {{ Math.max(0, plannedP3GiB - linuxReserveGiB) }} GiB。
              还要扣除 CloudOS 根系统实际占用、文件系统开销和已存映像。导入时以 P3 实际可用空间扣除安全余量为准（最低为 0）；P4 共享空间和盘尾预留空间均不计入。
            </div>
            <a-checkbox v-if="props.canApply" v-model:checked="acknowledged" aria-label="确认清空所选硬盘" :disabled="!!busy">
              我确认清空 {{ disk?.id }} 上的全部分区和数据。
            </a-checkbox>
            <a-typography-text v-else type="secondary">当前运行时仅支持预览，不可安装。</a-typography-text>
            <div v-if="props.canApply">
              <a-button type="primary" danger data-action="install-apply" :disabled="!canApply" :loading="busy === 'apply'" @click="install">清空所选硬盘并安装</a-button>
            </div>
          </a-space>
        </a-card>
      </template>

      <a-typography-text v-if="busy" type="secondary" role="status">{{ busy === "preview" ? "正在核对硬盘和安装源…" : "正在安装并等待读回结果，请勿拔盘、关机或重复操作。" }}</a-typography-text>
      <a-alert v-if="error" type="error" show-icon :message="error" />
      <a-card v-if="receipt" size="small" class="live-install-card live-install-receipt" data-install-receipt role="status">
        <a-space direction="vertical" :size="4">
          <a-typography-text strong>已写入 {{ receipt.disk }}。未验证硬盘首次启动。</a-typography-text>
          <a-typography-text v-if="receipt.bootRegistration === 'unconfigured'" type="secondary">尚未登记固件启动项，不代表可直接从硬盘启动。</a-typography-text>
          <a-typography-text v-else type="secondary">固件登记状态：{{ receipt.bootRegistration }}</a-typography-text>
        </a-space>
      </a-card>
      <div>
        <a-button data-action="maintenance-back" :disabled="!!busy" @click="emit('close')">
          <template #icon><ArrowLeftOutlined /></template>
          返回 Live 首页
        </a-button>
      </div>
    </a-space>
  </section>
</template>

<style scoped>
.live-install { min-width: 0; }
.live-install-stack { display: flex; width: 100%; }
.live-install-title { margin: 0 !important; }
.live-install-warning {
  display: flex; gap: 10px; align-items: flex-start; padding: 12px 14px;
  border: 1px solid #ffe58f; border-radius: 8px; background: #fffbe6; color: #614700;
}
.live-install-warning-icon { margin-top: 3px; color: #faad14; }
.live-install-card { width: 100%; background: #fff; border-radius: 8px; }
.live-install-field { display: grid; gap: 6px; }
.live-install-label { color: rgba(0, 0, 0, 0.88); font-size: 14px; }
.live-install-input, .live-install-select {
  box-sizing: border-box; width: 100%; min-height: 32px; padding: 4px 11px;
  border: 1px solid #d9d9d9; border-radius: 6px; background: #fff; color: rgba(0, 0, 0, 0.88);
  font: inherit; line-height: 1.5715; transition: border-color 0.2s, box-shadow 0.2s;
}
.live-install-input:hover, .live-install-select:hover { border-color: #4096ff; }
.live-install-input:focus-visible, .live-install-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.live-install-input:disabled, .live-install-select:disabled { color: rgba(0, 0, 0, 0.25); background: rgba(0, 0, 0, 0.04); cursor: not-allowed; }
.live-install-details { display: grid; gap: 6px 16px; grid-template-columns: auto minmax(0, 1fr); margin: 0; }
.live-install-details dt { color: rgba(0, 0, 0, 0.45); }
.live-install-details dd { margin: 0; overflow-wrap: anywhere; }
.live-install-list { display: grid; gap: 6px; margin: 0; padding-left: 20px; }
.live-install-receipt { border-color: #b7eb8f; background: #f6ffed; }
</style>
