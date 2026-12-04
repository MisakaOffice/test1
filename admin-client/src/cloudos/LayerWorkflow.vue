<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Alert, Button, Input, Modal, Space, Tag } from "ant-design-vue";
import { isCloudOSLayerIdentifier } from "./types";
import type {
  CloudOSLayerBootPlan, CloudOSLayerInfo, CloudOSLayerRequest, CloudOSLayerRole,
  CloudOSOperationFailure, CloudOSRuntimeApi, CloudOSSystem
} from "./types";

const props = defineProps<{
  system: CloudOSSystem;
  runtime: Pick<CloudOSRuntimeApi, "layerList" | "layerPrepare" | "layerPublish" | "layerReset" | "layerBootPlan">;
}>();
const emit = defineEmits<{ close: [] }>();

const role = ref<CloudOSLayerRole>("guest");
const version = ref("");
const currentVersion = ref("");
const versions = ref<string[]>([]);
const layer = ref<CloudOSLayerInfo>();
const plan = ref<CloudOSLayerBootPlan>();
const busy = ref(false);
const feedback = ref<{ type: "error" | "info" | "success"; message: string }>();
const writeAction = ref<"publish" | "reset">();
const password = ref("");
const newVersion = ref("");

const roleLabels: Record<CloudOSLayerRole, string> = { guest: "访客", user: "用户", admin: "管理员" };
const writeTitle = computed(() => writeAction.value === "publish" ? "发布新版本" : "重置角色差分层");
const canSubmit = computed(() => !busy.value && !!writeAction.value && !!layer.value?.version && !!password.value.trim() &&
  (writeAction.value === "reset" || (role.value === "admin" && isCloudOSLayerIdentifier(newVersion.value))));

function selection(): CloudOSLayerRequest {
  return { systemId: props.system.id, role: role.value, ...(version.value ? { version: version.value } : {}) };
}

async function run<Result extends CloudOSLayerInfo | CloudOSLayerBootPlan>(
  invoke: () => Promise<({ ok: true } & Result) | CloudOSOperationFailure>, apply: (result: Result) => void | Promise<void>
): Promise<void> {
  if (busy.value) return;
  busy.value = true;
  feedback.value = undefined;
  try {
    const result = await invoke();
    if (result.ok) await apply(result);
    else feedback.value = {
      type: result.errorCode === "cancelled" ? "info" : "error",
      message: result.message || result.errorCode || "分层操作失败。"
    };
  } catch (error) {
    feedback.value = { type: "error", message: error instanceof Error ? error.message : String(error) };
  } finally {
    busy.value = false;
  }
}

function showLayer(result: CloudOSLayerInfo): void {
  layer.value = result;
  versions.value = result.versions;
  if (!version.value) currentVersion.value = result.version;
}

function refreshLayers(): void {
  layer.value = undefined;
  plan.value = undefined;
  void run(() => props.runtime.layerList(selection()), showLayer);
}

function prepareLayer(): void {
  plan.value = undefined;
  void run(() => props.runtime.layerPrepare(selection()), (result) => {
    showLayer(result);
    feedback.value = { type: "success", message: "已准备 L2 差分层（未启动）" };
  });
}

function previewBoot(): void {
  plan.value = undefined;
  void run(() => props.runtime.layerBootPlan(selection()), (result) => { plan.value = result; });
}

function closeWrite(): void {
  writeAction.value = undefined;
  password.value = "";
  newVersion.value = "";
}

function openWrite(action: "publish" | "reset"): void {
  if (busy.value || !layer.value?.version || (action === "publish" && role.value !== "admin")) return;
  feedback.value = undefined;
  writeAction.value = action;
}

function submitWrite(): void {
  const sourceVersion = layer.value?.version;
  if (!canSubmit.value || !sourceVersion) return;
  const action = writeAction.value;
  const credential = password.value;
  const request = { ...selection(), version: sourceVersion };
  password.value = "";
  plan.value = undefined;

  void run(() => action === "publish"
    ? props.runtime.layerPublish({ ...request, role: "admin", newVersion: newVersion.value }, credential)
    : props.runtime.layerReset(request, credential), async (result) => {
    if (action === "publish") {
      version.value = result.version;
      currentVersion.value = "";
    }
    showLayer(result);
    feedback.value = {
      type: "success",
      message: action === "publish" ? `已发布新版本 ${result.version}（未启动）` : `已重置角色差分层：${result.version} · ${roleLabels[result.role]}`
    };
    closeWrite();
    if (action === "publish") {
      const current = await props.runtime.layerList({ systemId: request.systemId, role: request.role }).catch(() => undefined);
      if (current?.ok) currentVersion.value = current.version;
    }
  });
}

onMounted(refreshLayers);
</script>

<template>
  <Modal :open="true" title="QCOW2 镜像分层" :width="640" :mask-closable="false" :keyboard="!busy" :closable="!busy" @cancel="emit('close')">
    <Space direction="vertical" class="layer-workflow">
      <div><strong>{{ system.name }}</strong> · {{ system.id }}</div>
      <Alert type="info" show-icon message="在受管镜像库中选择版本和角色，无需选择物理目标磁盘。" description="准备 L2 只创建或复用差分层，不启动系统；版本切换只影响此处选择。" />
      <div class="layer-fields">
        <label>
          <span>镜像版本</span>
          <select v-model="version" aria-label="镜像版本" :disabled="busy || !!writeAction" @change="refreshLayers">
            <option value="">{{ currentVersion ? `当前版本（${currentVersion}）` : "当前版本" }}</option>
            <option v-for="available in versions" :key="available" :value="available">{{ available }}</option>
          </select>
        </label>
        <label>
          <span>分层角色</span>
          <select v-model="role" aria-label="分层角色" :disabled="busy || !!writeAction" @change="refreshLayers">
            <option v-for="(label, value) in roleLabels" :key="value" :value="value">{{ label }}（{{ value }}）</option>
          </select>
        </label>
      </div>
      <div v-if="layer">所选版本：{{ layer.version || "未初始化" }} · 镜像：{{ layer.image || "暂无" }}</div>
      <Alert v-if="feedback" :type="feedback.type" show-icon :message="feedback.message" />
      <Space wrap>
        <Button data-action="layer-list" :disabled="busy || !!writeAction" @click="refreshLayers">刷新版本</Button>
        <Button type="primary" data-action="layer-prepare" :disabled="busy || !!writeAction" @click="prepareLayer">准备 L2 差分层</Button>
        <Button data-action="layer-boot-plan" :disabled="busy || !!writeAction" @click="previewBoot">查看启动计划（只读）</Button>
      </Space>
      <div>
        <strong>启动条件：</strong>UEFI 固件交接需要兼容的 EFI 加载器和可读取的镜像卷；Windows 需要启动级存储驱动在退出 UEFI Boot Services 后接管同一镜像链。
      </div>
      <Alert v-if="plan" :type="plan.ready ? 'info' : 'warning'" show-icon :message="plan.ready ? '预检通过（未启动）' : '尚不满足启动条件'">
        <template #description><Tag>{{ plan.status }}</Tag>{{ plan.reason }}</template>
      </Alert>
      <Space wrap>
        <Button data-action="layer-publish" :disabled="busy || !!writeAction || !layer?.version || role !== 'admin'" @click="openWrite('publish')">发布新版本</Button>
        <Button danger data-action="layer-reset" :disabled="busy || !!writeAction || !layer?.version" @click="openWrite('reset')">重置角色差分层</Button>
      </Space>
      <template v-if="writeAction">
        <Alert type="warning" show-icon :message="`${writeTitle}：${layer?.version} · ${roleLabels[role]}`" :description="writeAction === 'publish'
          ? '将管理员差分层发布为新的镜像版本。需要分层管理员凭据，并在系统对话框确认。'
          : '所选角色差分层的修改将被丢弃。需要分层管理员凭据，并在系统对话框确认。'" />
        <Input v-if="writeAction === 'publish'" v-model:value="newVersion" aria-label="新版本标识" placeholder="新版本标识，例如 v2.1" :maxlength="128" :disabled="busy" />
        <Input v-model:value="password" type="password" aria-label="分层管理员密码" placeholder="分层管理员密码" autocomplete="off" :maxlength="1024" :disabled="busy" />
        <Space>
          <Button :disabled="busy" @click="closeWrite">取消授权</Button>
          <Button type="primary" :danger="writeAction === 'reset'" data-action="submit-layer-write" :disabled="!canSubmit" @click="submitWrite">授权并确认{{ writeTitle }}</Button>
        </Space>
      </template>
      <div v-if="busy" role="status">正在处理分层请求…</div>
    </Space>
    <template #footer><Button :disabled="busy" @click="emit('close')">关闭分层菜单</Button></template>
  </Modal>
</template>

<style scoped>
.layer-workflow {
  width: 100%;
}

.layer-fields {
  display: flex;
  flex-wrap: wrap;
  gap: 12px;
}

.layer-fields label {
  display: flex;
  flex: 1;
  flex-direction: column;
  gap: 4px;
}

.layer-fields select {
  padding: 6px 10px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
}
</style>
