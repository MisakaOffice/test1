<script setup lang="ts">
import { computed, onMounted, ref, useId } from "vue";
import { Alert, Button, Modal, Space, Tag } from "ant-design-vue";
import NativeLayoutPreview from "./NativeLayoutPreview.vue";
import { CLOUDOS_NATIVE_DISK_GB, isCloudOSNativeIdentifier, isCloudOSNativeSizeGib } from "../contracts/native-types";
import type {
  CloudOSNativeExportRequest, CloudOSNativeSelection, CloudOSNativeStatus, CloudOSNativeStatusResult
} from "../contracts/native-types";
import type { CloudOSLayerRole, CloudOSRuntimeApi, CloudOSSystem } from "../contracts/types";

const props = defineProps<{ system: CloudOSSystem; runtime: CloudOSRuntimeApi }>();
const emit = defineEmits<{ close: [] }>();

const roleLabels: Record<CloudOSLayerRole, string> = { guest: "访客", user: "用户", admin: "管理员" };
const dataLabels = { unavailable: "当前终端未绑定个人盘", "not-created": "未创建", available: "可用", error: "不可用（请检查数据盘状态）" };
const savedExportLabels: Record<string, string> = { "snapshot-saved": "已保存命名快照", "version-published": "已发布新版本" };
const versionSuggestions = useId();
const version = ref("");
const versions = ref<string[]>([]);
const role = ref<CloudOSLayerRole | "">("");
const status = ref<CloudOSNativeStatus>();
const size = ref<number | string>(8);
const exportName = ref("");
const busy = ref(false);
const bootPending = ref(false);
const feedback = ref<{ type: "error" | "info" | "success" | "warning"; message: string }>();

const validVersion = computed(() => !version.value || isCloudOSNativeIdentifier(version.value));
const selectedVersion = computed(() => version.value || status.value?.version);
const selectedRole = computed(() => role.value || status.value?.role);
const canCreate = computed(() => selectedRole.value === "user" && status.value?.data_state === "not-created");
const validSize = computed(() => isCloudOSNativeSizeGib(size.value));
const canExport = computed(() => !!status.value && !!selectedVersion.value && selectedRole.value === "admin" &&
  isCloudOSNativeIdentifier(exportName.value));

function selection(): CloudOSNativeSelection {
  return { systemId: props.system.id, ...(version.value ? { version: version.value } : {}), ...(role.value ? { role: role.value } : {}) };
}

function resolvedSelection(): CloudOSNativeSelection {
  return { ...selection(), ...(selectedVersion.value ? { version: selectedVersion.value } : {}), ...(selectedRole.value ? { role: selectedRole.value } : {}) };
}

function resetSelection(): void {
  status.value = undefined;
  bootPending.value = false;
  feedback.value = undefined;
}

function message(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

async function run(action: () => Promise<void>): Promise<void> {
  if (busy.value) return;
  busy.value = true;
  feedback.value = undefined;
  try {
    await action();
  } catch (error) {
    feedback.value = { type: "error", message: message(error) };
  } finally {
    busy.value = false;
  }
}

function accept(result: CloudOSNativeStatusResult): result is { ok: true } & CloudOSNativeStatus {
  if (!result.ok) {
    feedback.value = { type: result.errorCode === "cancelled" ? "info" : "error", message: result.message || "单盘原生桌面操作失败。" };
    return false;
  }
  return true;
}

function updateVersions(catalog: string[] = []): void {
  versions.value = [...new Set(catalog)];
}

async function readStatus(): Promise<void> {
  status.value = undefined;
  updateVersions();
  try {
    const result = await props.runtime.nativeStatus(selection());
    if (!accept(result)) return;
    status.value = result;
    updateVersions(result.versions);
  } catch (error) {
    feedback.value = { type: "error", message: message(error) };
  }
}

function refreshStatus(): void {
  if (busy.value || bootPending.value) return;
  resetSelection();
  if (!validVersion.value) return;
  void run(readStatus);
}

function changeSystem(action: "nativePrepare" | "nativeReset" | "nativeStart"): void {
  if (bootPending.value || !status.value || !validVersion.value || (action === "nativeStart" && !status.value.ready) ||
    (action === "nativeReset" && !selectedVersion.value)) return;
  void run(async () => {
    bootPending.value = false;
    const result = await props.runtime[action](action === "nativePrepare" ? selection() : resolvedSelection());
    if (!accept(result)) {
      if (action === "nativeStart" && result.errorCode !== "cancelled") status.value = undefined;
      return;
    }
    if (action === "nativeReset") {
      await readStatus();
      feedback.value = status.value
        ? { type: "info", message: "还原请求已处理（未启动）" }
        : { type: "warning", message: ["还原请求已处理（未启动），但未能刷新启动候选。", feedback.value?.message].filter(Boolean).join(" · ") };
      return;
    }
    status.value = result;
    if (action === "nativePrepare" && result.versions !== undefined) updateVersions(result.versions);
    bootPending.value = action === "nativeStart" && result.ready === true && result.boot_next === true;
    if (!bootPending.value) {
      const detail = action === "nativePrepare" ? "准备请求已处理（未启动）" : "尚未安排下一次引导，未重启。";
      feedback.value = { type: "info", message: detail };
    }
  });
}

function createDataDisk(): void {
  const sizeGib = size.value;
  if (bootPending.value || !canCreate.value || !isCloudOSNativeSizeGib(sizeGib)) return;
  void run(async () => {
    bootPending.value = false;
    const result = await props.runtime.nativeDataCreate(sizeGib);
    if (!accept(result) || !status.value) return;
    status.value = { ...status.value, data_state: result.data_state, data_size_gib: result.data_size_gib };
    feedback.value = { type: "info", message: result.reason || result.status };
  });
}

function exportSystem(action: "nativeSnapshot" | "nativePublish"): void {
  const sourceVersion = selectedVersion.value;
  if (bootPending.value || !canExport.value || !sourceVersion) return;
  const request: CloudOSNativeExportRequest = { systemId: props.system.id, version: sourceVersion, role: "admin", name: exportName.value };
  void run(async () => {
    bootPending.value = false;
    const result = await props.runtime[action](request);
    if (!accept(result)) return;
    updateVersions(result.versions);
    const savedLabel = savedExportLabels[result.status];
    const outcome = savedLabel ? `${savedLabel}：${request.name}（未启动）` : result.status;
    feedback.value = { type: savedLabel ? "success" : "info", message: [outcome, result.reason].filter(Boolean).join(" · ") };
    status.value = undefined;
    exportName.value = "";
  });
}

function reboot(): void {
  if (!bootPending.value) return;
  void run(async () => {
    bootPending.value = false;
    const result = await props.runtime.reboot();
    feedback.value = { type: result.ok ? "success" : result.errorCode === "cancelled" ? "info" : "error", message: result.message };
  });
}

function closeWorkflow(): void {
  if (!busy.value && !bootPending.value) emit("close");
}

onMounted(refreshStatus);
</script>

<template>
  <Modal :open="true" title="单盘原生桌面" :width="720" :style="{ top: '5vh' }" :mask-closable="false" :keyboard="!busy && !bootPending" :closable="!busy && !bootPending" @cancel="closeWorkflow">
    <div class="native-workflow">
      <div><strong>{{ system.name }}</strong> · {{ system.id }}</div>
      <Alert type="info" show-icon message="使用同一块 SSD 的 NTFS 系统缓存，无需选择物理目标磁盘。" description="准备不等于启动验证通过；不会自动创建数据盘，也不会回退到整盘物化。" />

      <section class="native-section" aria-label="启动候选">
        <h3>启动候选</h3>
        <div class="native-muted">候选是所选镜像、版本与角色。通过预检不等于已启动，也不会更改固件默认顺序。</div>
        <div class="native-fields">
          <label>
            <span>镜像版本（历史或手填）</span>
            <input v-model="version" :list="versionSuggestions" aria-label="原生镜像版本" placeholder="留空由运行时选择" maxlength="128" :disabled="busy || bootPending" @input="resetSelection" @change="refreshStatus" @keydown.enter.prevent="refreshStatus" />
            <datalist :id="versionSuggestions"><option v-for="item in versions" :key="item" :value="item" /></datalist>
          </label>
          <label>
            <span>桌面角色</span>
            <select v-model="role" aria-label="原生桌面角色" :disabled="busy || bootPending" @change="refreshStatus">
              <option value="">运行时默认</option>
              <option v-for="(label, value) in roleLabels" :key="value" :value="value">{{ label }}（{{ value }}）</option>
            </select>
          </label>
        </div>
        <Alert v-if="!validVersion" type="warning" message="版本只能填写受管标识，不能填写文件路径。" />
        <div v-if="status">
          <Tag :color="status.ready ? 'green' : 'orange'">{{ status.ready ? "启动条件已核验" : "待准备 / 验证" }}</Tag>
          <Tag>{{ status.status }}</Tag>
          <span v-if="status.version">版本：{{ status.version }}</span><span v-if="status.role"> · {{ roleLabels[status.role] }}</span>
          <div v-if="status.reason">{{ status.reason }}</div>
        </div>
        <Alert v-if="status?.status === 'unconfigured'" type="info" message="请联系终端运维，使用受信任的运维介质安装或核对终端登记，再点「刷新状态（只读）」。" />
        <Space wrap>
          <Button data-action="native-status" :disabled="busy || !validVersion || bootPending" @click="refreshStatus">刷新状态（只读）</Button>
          <Button data-action="native-prepare" :disabled="busy || !status || bootPending" @click="changeSystem('nativePrepare')">准备原生桌面</Button>
          <Button type="primary" data-action="native-start" :disabled="busy || !status?.ready || bootPending" @click="changeSystem('nativeStart')">启动系统（C:）</Button>
          <Button danger data-action="native-reset" :disabled="busy || !status || !selectedVersion || bootPending" @click="changeSystem('nativeReset')">还原系统（仅 C:）</Button>
        </Space>
        <div class="native-muted">准备、还原与导出需要在本机确认，仍须通过终端登记和运行时核验。角色仅决定所选工作层。</div>
        <details class="native-muted">
          <summary>还原策略（说明）</summary>
          <ul>
            <li><strong>保留系统改动（默认）</strong>：同一版本和角色启动时沿用现有 C: 工作层。</li>
            <li><strong>按需手动还原</strong>：在本机确认后重置当前活动的 C:，不改变仓库默认版本或个人盘。</li>
            <li><strong>访客启动前自动还原</strong>：仅由终端配置，本页不显示开关状态，也不修改配置。启用后只重置访客 C:。</li>
          </ul>
        </details>
        <Alert v-if="bootPending" type="warning" show-icon message="已安排一次性引导。尚未重启。" />
        <Button v-if="bootPending" type="primary" danger data-action="native-reboot" :disabled="busy" @click="reboot">确认重启…</Button>
      </section>

      <section class="native-section" aria-label="我的数据盘">
        <h3>我的数据盘</h3>
        <div>{{ status ? dataLabels[status.data_state] : "状态未核验" }}<template v-if="status?.data_state === 'available' && status.data_size_gib !== undefined"> · {{ status.data_size_gib }} GiB</template></div>
        <div class="native-muted">默认不创建。独立 VHDX 内的 NTFS 数据卷用于保存个人文件，不会新建物理分区。仅限用户角色；绑定用户登录、核验通过且 D: 空闲时才挂载为 Windows D:。</div>
        <div class="native-muted">没有个人盘也能启动 C:；系统还原不影响个人盘。C: 上的文件不会自动移入 D:。</div>
        <Space v-if="canCreate" wrap>
          <label class="native-size-label">
            <span>容量上限（GiB）</span>
            <input v-model.number="size" type="number" min="1" max="1024" step="1" aria-label="数据盘容量（GiB）" :disabled="busy || bootPending" />
          </label>
          <Button data-action="native-data-create" :disabled="busy || !validSize || bootPending" @click="createDataDisk">创建我的数据盘…</Button>
        </Space>
      </section>

      <section v-if="selectedRole === 'admin'" class="native-section" aria-label="原生快照与发布">
        <h3>原生快照与发布</h3>
        <div class="native-muted">来源：{{ selectedVersion || "未核验" }} · 仅导出系统盘，需要匹配的可信 WinPE 交接。</div>
        <Space wrap>
          <input v-model="exportName" aria-label="新快照或版本标识" placeholder="新快照或版本标识" maxlength="128" :disabled="busy || bootPending" />
          <Button data-action="native-snapshot" :disabled="busy || !canExport || bootPending" @click="exportSystem('nativeSnapshot')">新增命名快照…</Button>
          <Button data-action="native-publish" :disabled="busy || !canExport || bootPending" @click="exportSystem('nativePublish')">发布新版本…</Button>
        </Space>
      </section>

      <Alert v-if="feedback" :type="feedback.type" show-icon :message="feedback.message" />
      <div v-if="busy" role="status">正在处理原生桌面请求…</div>

      <NativeLayoutPreview :capacities="CLOUDOS_NATIVE_DISK_GB" :load-layout="props.runtime.nativeLayout" />
    </div>
    <template #footer><Button :disabled="busy || bootPending" @click="closeWorkflow">关闭原生桌面菜单</Button></template>
  </Modal>
</template>

<style scoped>
.native-workflow, .native-section {
  display: grid;
  gap: 8px;
}

.native-workflow {
  max-height: calc(90vh - 116px);
  overflow-y: auto;
  padding: 1px 4px 1px 1px;
}

.native-section {
  border-top: 1px solid #e5e7eb;
  padding-top: 10px;
}

.native-section h3 {
  margin: 0;
  font-size: 1rem;
}

.native-fields {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.native-fields label {
  display: grid;
  flex: 1;
  gap: 4px;
}

.native-size-label {
  display: inline-flex;
  align-items: center;
  gap: 8px;
}

input, select {
  min-width: 0;
  padding: 6px 10px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
}

.native-muted {
  color: #595959;
}
</style>
