<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { Alert, Button, Card, Checkbox, Input, Modal, Space, Tag } from "ant-design-vue";
import ImportMediaPicker from "../cloudos/ImportMediaPicker.vue";
import LayerWorkflow from "../cloudos/LayerWorkflow.vue";
import NativeDeploymentGuide from "../cloudos/NativeDeploymentGuide.vue";
import NativeDesktopWorkflow from "../cloudos/NativeDesktopWorkflow.vue";
import type { CloudOSDiscovery, CloudOSOperationResult, CloudOSRuntimeApi, CloudOSSystem } from "../cloudos/types";

const props = defineProps<{ runtime: CloudOSRuntimeApi }>();
const discovery = ref<CloudOSDiscovery>({ systems: [], snapshots: [], targetDisks: [] });
const discoveryAvailable = ref(false);
const selectedSystemId = ref("");
const layerSystem = ref<CloudOSSystem>();
const nativeSystem = ref<CloudOSSystem>();
const deploymentGuideOpen = ref(false);
const selectedSnapshotId = ref("");
const selectedDiskPath = ref("");
const operation = ref("");
const operationError = ref("");
const operationMessage = ref("");
const acknowledged = ref(false);
const loading = ref(false);
const loginOpen = ref(false);
const addImageOpen = ref(false);
const mediaPickerOpen = ref(false);
const loginPassword = ref("");
const loginError = ref("");
let pendingAdminAction: (() => void) | undefined;
const adminLoggedIn = ref(false);
const operationProgress = ref<number | undefined>();
const operationStage = ref("");
const importStarted = ref(false);
const legacyBootPending = ref(false);

const selectedSystem = computed(() => discovery.value.systems.find((item) => item.id === selectedSystemId.value));
const selectedSnapshot = computed(() => discovery.value.snapshots.find((item) => item.id === selectedSnapshotId.value));
const eligibleDisks = computed(() => discovery.value.targetDisks.filter((disk) => !disk.systemDisk));
const targetDisk = computed(() => eligibleDisks.value.find((disk) => disk.path === selectedDiskPath.value));

function errorMessage(error: unknown): string {
  return error instanceof Error ? error.message : String(error);
}

function resultError(result: CloudOSOperationResult): string {
  return result.errorCode ? `${result.errorCode}: ${result.message}` : result.message;
}

async function refresh(): Promise<void> {
  loading.value = true;
  operationError.value = "";
  try {
    const result = await props.runtime.discover();
    if (!("systems" in result)) throw new Error(resultError(result));
    discovery.value = result;
    discoveryAvailable.value = true;
    if (!selectedSystem.value) selectedSystemId.value = result.systems[0]?.id ?? "";
    if (!selectedSnapshot.value) selectedSnapshotId.value = result.snapshots[0]?.id ?? "";
    if (!targetDisk.value) selectedDiskPath.value = eligibleDisks.value.length === 1 ? eligibleDisks.value[0].path : "";
  } catch (error) {
    discoveryAvailable.value = false;
    operationError.value = errorMessage(error);
  } finally {
    loading.value = false;
  }
}

async function runImport(action: () => Promise<CloudOSOperationResult>): Promise<CloudOSOperationResult> {
  if (!adminLoggedIn.value || importStarted.value || loading.value) {
    return { ok: false, message: "当前无法导入镜像，请稍后重试" };
  }
  importStarted.value = true;
  loading.value = true;
  operationError.value = "";
  operationMessage.value = "";
  try {
    const result = await action();
    if (result.ok) {
      operationMessage.value = result.message || "系统导入成功";
      operationProgress.value = result.progress;
      operationStage.value = result.stage || "ready";
      await refresh();
    }
    return result;
  } catch (error) {
    return { ok: false, message: errorMessage(error) };
  } finally {
    importStarted.value = false;
    loading.value = false;
  }
}

function requireAdmin(action: () => void): void {
  if (!adminLoggedIn.value) {
    openLogin(action);
    return;
  }
  action();
}

function openLogin(action?: () => void): void {
  pendingAdminAction = action;
  loginError.value = "";
  loginPassword.value = "";
  loginOpen.value = true;
}

function login(): void {
  if (!loginPassword.value.trim()) {
    loginError.value = "请输入管理员密码";
    return;
  }
  adminLoggedIn.value = true;
  loginPassword.value = "";
  loginOpen.value = false;
  operationMessage.value = "已进入管理员模式";
  const action = pendingAdminAction;
  pendingAdminAction = undefined;
  action?.();
}

function logout(): void {
  if (importStarted.value) return;
  adminLoggedIn.value = false;
  addImageOpen.value = false;
  mediaPickerOpen.value = false;
  operationMessage.value = "已退出管理员模式，当前为访客模式";
}

function openAddImage(): void {
  if (importStarted.value || mediaPickerOpen.value) return;
  requireAdmin(() => { addImageOpen.value = true; });
}

async function confirmImport(): Promise<void> {
  if (!adminLoggedIn.value || !addImageOpen.value || loading.value || importStarted.value) return;
  addImageOpen.value = false;
  const result = await runImport(() => props.runtime.importSystem(""));
  if (!result.ok && result.errorCode !== "cancelled") operationError.value = resultError(result);
}

function openMediaPicker(): void {
  if (!adminLoggedIn.value || !addImageOpen.value || loading.value || importStarted.value) return;
  addImageOpen.value = false;
  mediaPickerOpen.value = true;
}

async function importMediaImage(deviceId: string, relativePath: string): Promise<CloudOSOperationResult> {
  if (!mediaPickerOpen.value) return { ok: false, message: "请重新打开镜像导入对话框" };
  return runImport(() => props.runtime.importMediaImage(deviceId, relativePath));
}

function openOperation(name: string, systemId?: string): void {
  if (loading.value || legacyBootPending.value) return;
  if (systemId) selectedSystemId.value = systemId;
  if (!discoveryAvailable.value || !targetDisk.value) {
    operationError.value = "请刷新设备并选择可用的目标磁盘";
    return;
  }
  operation.value = name;
  acknowledged.value = false;
  operationError.value = "";
  operationMessage.value = "";
}

function openNativeWorkflow(system: CloudOSSystem): void {
  if (loading.value || legacyBootPending.value || !discoveryAvailable.value || !system.id) return;
  selectedSystemId.value = system.id;
  nativeSystem.value = system;
}

function closeOperation(): void {
  if (!loading.value) {
    operation.value = "";
    operationError.value = "";
  }
}

async function executeOperation(): Promise<void> {
  if (loading.value || !acknowledged.value || !targetDisk.value || !discoveryAvailable.value) return;
  loading.value = true;
  operationError.value = "";
  const diskPath = targetDisk.value.path;
  const useMaterialize = operation.value === "materialize";
  const request = {
    systemId: selectedSystemId.value,
    imagePath: selectedSystem.value?.imagePath,
    snapshotId: selectedSnapshotId.value,
    targetDisk: diskPath,
    confirmTargetDisk: diskPath
  };
  const invoke = (dryRun: boolean) => {
    const payload = { ...request, dryRun, allowDestructive: !dryRun, destructiveAcknowledged: !dryRun };
    return useMaterialize ? props.runtime.materialize(payload) : props.runtime.restoreSnapshot(payload);
  };
  try {
    const preview = await invoke(true);
    if (!preview.ok) throw new Error(resultError(preview));
    const result = await invoke(false);
    if (!result.ok) throw new Error(resultError(result));
    operationMessage.value = result.message;
    operationProgress.value = result.progress;
    operationStage.value = result.stage || "completed";
    operation.value = "";
    legacyBootPending.value = result.boot_entry?.boot_next === true;
  } catch (error) {
    operationError.value = errorMessage(error);
  } finally {
    loading.value = false;
  }
}

function rebootAfterLegacyOperation(): void {
  if (loading.value || !legacyBootPending.value) return;
  legacyBootPending.value = false;
  void runSafeAction(props.runtime.reboot);
}

async function runSafeAction(action: () => Promise<CloudOSOperationResult>): Promise<void> {
  if (loading.value) return;
  loading.value = true;
  operationError.value = "";
  try {
    const result = await action();
    if (result.ok) operationMessage.value = result.message;
    else operationError.value = resultError(result);
  } catch (error) {
    operationError.value = errorMessage(error);
  } finally {
    loading.value = false;
  }
}

onMounted(refresh);
</script>

<template>
  <main class="cloudos-kiosk">
    <header class="cloudos-kiosk-header">
      <div class="cloudos-brand-block">
        <div class="cloudos-kicker">TCI CLOUD DESKTOP</div>
        <h1>希沃云桌面系统</h1>
        <p>终端本地启动 · 镜像还原 · 管理员更新模式</p>
      </div>
      <Space>
        <Tag :color="adminLoggedIn ? 'green' : 'blue'">{{ adminLoggedIn ? "管理员模式" : "访客模式" }}</Tag>
        <Button v-if="adminLoggedIn" ghost :disabled="importStarted" @click="logout">退出管理员</Button>
        <Button ghost data-action="refresh" @click="refresh" :loading="loading">刷新</Button>
      </Space>
    </header>

    <Alert v-if="operationError" type="error" show-icon :message="operationError" closable @close="operationError = ''" />
    <Alert v-if="operationMessage" type="success" show-icon :message="operationMessage" closable @close="operationMessage = ''" />
    <Alert v-if="legacyBootPending" type="warning" show-icon message="整盘操作已安排一次性引导。尚未重启。">
      <template #action><Button :disabled="loading" data-action="legacy-reboot" @click="rebootAfterLegacyOperation">确认重启</Button></template>
    </Alert>
    <div v-if="loading && operation" class="cloudos-operation-strip" role="status">
      <span class="cloudos-spinner" aria-hidden="true" />
      <span>{{ operation === "materialize" ? "正在准备 Windows 裸机启动" : "正在校验并恢复快照" }}</span>
      <span v-if="operationStage" class="cloudos-operation-stage">{{ operationStage }}</span>
      <span v-if="operationProgress !== undefined">{{ operationProgress }}%</span>
    </div>

    <section class="cloudos-kiosk-grid">
      <div class="cloudos-system-panel">
        <div class="cloudos-panel-heading">
          <div>
            <div class="section-heading">选择镜像</div>
            <div class="cloudos-panel-subtitle">选择需要启动的本地系统镜像</div>
          </div>
          <Space wrap>
            <Button type="primary" data-action="import-system" :loading="importStarted" @click="openAddImage">添加镜像</Button>
            <Button ghost data-action="open-native-deployment-guide" @click="deploymentGuideOpen = true">单盘部署指南/容量预览</Button>
          </Space>
        </div>
        <div class="cloudos-system-cards">
          <Card
            v-for="system in discovery.systems"
            :key="system.id"
            class="cloudos-system-card"
            :class="{ selected: system.id === selectedSystemId }"
            @click="selectedSystemId = system.id"
          >
            <template #title>{{ system.name }}</template>
            <template #extra><Tag v-if="system.id === selectedSystemId" color="blue">已选择</Tag></template>
            <div class="system-card-meta">{{ system.osType }} · {{ system.bootMode }}</div>
            <div class="system-card-snapshot">{{ system.snapshotId || "本地基础镜像" }}</div>
            <div class="system-card-status"><span class="status-dot" />{{ system.ready || system.status === 'ready' ? '就绪' : '镜像不可用' }}</div>
            <Space class="system-card-actions" wrap>
              <Button type="primary" data-action="open-native-workflow" :disabled="loading || legacyBootPending || !discoveryAvailable || !system.id" @click.stop="openNativeWorkflow(system)">单盘原生桌面</Button>
              <Button data-action="open-layer-workflow" :disabled="loading || !discoveryAvailable || !system.id" @click.stop="layerSystem = system">QCOW2 分层</Button>
              <Button data-action="materialize" :disabled="loading || legacyBootPending || (!system.ready && system.status !== 'ready')" @click.stop="openOperation('materialize', system.id)">D15 整盘物化</Button>
            </Space>
          </Card>
        </div>
        <Alert v-if="discovery.systems.length === 0" type="info" show-icon message="暂无本地镜像" description="请点击“添加镜像”，选择 QCOW2 文件导入。" />
      </div>

      <aside class="cloudos-side-panel">
        <div class="section-heading">设备信息</div>
        <Card size="small" class="terminal-info-card">
          <div class="terminal-info-title">CloudOS Terminal</div>
          <div class="muted">模式：{{ adminLoggedIn ? "管理员更新模式" : "访客模式" }}</div>
        </Card>
        <div class="section-heading">旧版整盘操作 · 目标磁盘</div>
        <select v-if="eligibleDisks.length" v-model="selectedDiskPath" class="cloudos-select" aria-label="目标磁盘" :disabled="loading || !!operation">
          <option value="" disabled>请选择目标磁盘</option>
          <option v-for="disk in eligibleDisks" :key="disk.path" :value="disk.path">{{ disk.model }}（{{ disk.path }}）</option>
        </select>
        <Card v-if="targetDisk" size="small">
          <div class="disk-name">{{ targetDisk.model }}</div>
          <div class="muted">{{ targetDisk.path }}</div>
          <div class="muted">序列号：{{ targetDisk.serial || "未知" }}</div>
          <div class="muted">容量：{{ Math.round(targetDisk.sizeBytes / 1000000000) }} GB</div>
        </Card>
        <Alert v-else-if="!eligibleDisks.length" type="info" message="未发现独立目标磁盘，仅限制旧版整盘操作。" />

        <div class="section-heading snapshot-heading">整盘快照恢复</div>
        <select v-model="selectedSnapshotId" class="cloudos-select">
          <option v-for="snapshot in discovery.snapshots" :key="snapshot.id" :value="snapshot.id">{{ snapshot.name }} · {{ snapshot.id }}</option>
        </select>
        <Button block :disabled="loading || legacyBootPending || !selectedSnapshot" data-action="restore-snapshot" @click="openOperation('restore')">恢复选中快照</Button>
      </aside>
    </section>

    <nav class="cloudos-bottom-actions" aria-label="CloudOS 操作">
      <button class="cloudos-bottom-action" @click="openLogin()">
        <span class="cloudos-bottom-icon">♙</span><span>{{ adminLoggedIn ? "管理员" : "未登录" }}</span>
      </button>
      <button class="cloudos-bottom-action power" :disabled="loading || legacyBootPending" @click="runSafeAction(props.runtime.shutdown)">
        <span class="cloudos-bottom-icon">⏻</span><span>关机</span>
      </button>
    </nav>

    <LayerWorkflow v-if="layerSystem" :system="layerSystem" :runtime="props.runtime" @close="layerSystem = undefined" />
    <NativeDesktopWorkflow v-if="nativeSystem" :system="nativeSystem" :runtime="props.runtime" @close="nativeSystem = undefined" />
    <NativeDeploymentGuide v-if="deploymentGuideOpen" :load-layout="props.runtime.nativeLayout" @close="deploymentGuideOpen = false" />

    <Modal v-model:open="loginOpen" title="管理员登录" ok-text="登录" cancel-text="取消" @ok="login">
      <div class="login-modal-copy">此处只切换菜单模式，不授予本机身份或维护权限。单盘部署、从 U 盘导入或首次准备请联系终端运维，在已有的受信任维护会话中进行。</div>
      <Alert v-if="loginError" type="error" show-icon :message="loginError" />
      <Input v-model:value="loginPassword" type="password" placeholder="请输入管理员密码" @press-enter="login" />
    </Modal>

    <Modal v-model:open="addImageOpen" title="添加镜像" ok-text="选择并导入" cancel-text="取消" :ok-button-props="{ disabled: loading }" :confirm-loading="importStarted" @ok="confirmImport">
      <div class="add-image-dropzone">
        <div class="add-image-icon">▱</div>
        <div class="add-image-title">导入本地 QCOW2 镜像</div>
        <div class="muted">本地文件：点击“选择并导入”打开本机文件选择器。支持 .qcow2 / .qcow。导入只登记镜像，不会核验单盘原生启动条件。</div>
      </div>
      <div class="import-maintenance-copy">从 U 盘导入请使用已有的受信任维护会话；完成后刷新镜像列表。</div>
      <Button block class="add-image-media" data-action="open-import-media" :disabled="loading" @click="openMediaPicker">U 盘 / 移动硬盘</Button>
    </Modal>

    <ImportMediaPicker
      v-if="mediaPickerOpen"
      :runtime="props.runtime"
      :import-image="importMediaImage"
      :disabled="loading"
      @close="mediaPickerOpen = false"
    />

    <Modal :open="operation === 'materialize' || operation === 'restore'" :title="operation === 'materialize' ? '确认覆盖目标磁盘' : '确认恢复快照'" ok-text="确认执行" cancel-text="取消" :confirm-loading="loading" @ok="executeOperation" @cancel="closeOperation">
      <Alert v-if="operationError" type="error" show-icon :message="operationError" />
      <Alert type="warning" show-icon message="此操作会覆盖独立目标磁盘。仅在后端安排一次性引导后，才可另行确认重启。" />
      <p v-if="operation === 'materialize'">系统：{{ selectedSystem?.name }}</p>
      <p v-else>快照：{{ selectedSnapshot?.name }}</p>
      <p>目标：{{ targetDisk?.model }}（{{ targetDisk?.path }}）</p>
      <Checkbox v-model:checked="acknowledged">我确认目标磁盘可以被覆盖</Checkbox>
      <template #footer>
        <Button :disabled="loading" @click="closeOperation">取消</Button>
        <Button type="primary" danger :disabled="!acknowledged" :loading="loading" data-action="confirm-materialize" v-if="operation === 'materialize'" @click="executeOperation">确认物化</Button>
        <Button type="primary" danger :disabled="!acknowledged" :loading="loading" data-action="confirm-restore" v-else @click="executeOperation">确认恢复</Button>
      </template>
    </Modal>
  </main>
</template>

<style scoped>
.import-maintenance-copy,
.add-image-media {
  margin-top: 12px;
}
</style>
