<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import {
  CloudOutlined, DesktopOutlined, DownOutlined, GlobalOutlined, InfoCircleFilled, InfoCircleOutlined,
  PlusOutlined, PoweroffOutlined, ReloadOutlined, SettingOutlined
} from "@ant-design/icons-vue";
import {
  Alert as AAlert, Button as AButton, Checkbox as ACheckbox, Col as ACol, Dropdown as ADropdown,
  Menu as AMenu, MenuItem as AMenuItem, Modal as AModal, Row as ARow
} from "ant-design-vue";
import AddSystemPanel from "./AddSystemPanel.vue";
import IconChoices from "../../shared/IconChoices.vue";
import SystemCardView from "./SystemCard.vue";
import InstanceStartPanel from "../boot/InstanceStartPanel.vue";
import DefaultBootSettings from "./DefaultBootSettings.vue";
import type { SystemAction, SystemCardModel } from "./system-menu";
import type { DesktopModel } from "./useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const hostname = typeof navigator !== "undefined" && "hostname" in navigator
  ? String((navigator as Navigator & { hostname?: string }).hostname || "")
  : "";
const recoveryHints = {
  enroll: "恢复将完成先前确认的导入。",
  delete: "恢复将完成先前确认的删除。",
  "win-save": "恢复将完成先前确认的 Windows「合并并还原」，将系统盘更改保存到 V1。",
  "win-discard": "恢复将完成先前确认的 Windows「放弃并还原」，不还原期间的系统盘更改将丢失，无法撤销。"
};
const {
  props, addNotice, inspected, recovering, systemId, desktop, autoStartId, selectedValue, boot, bootLocked,
  pending, locked, importError, pendingOperation, confirmRecovery, recoverError, recoverNotice,
  recoverPending, systemCards, showGrid, addStep, addSource, canReceiveNew, sourceChoices, canContinueAdd,
  chooseAddSource, continueAdd, systemAdded, startReason, readMenuState, cardMenu, openPanel, cardCanStart,
  startCard, warmCard, recoverP3, supports, openDefaultBoot, selectSystem, dialog, showLan, showDefaultBoot
} = view.model;

const powerAction = ref<"reboot" | "shutdown">();
const powerBusy = ref(false);
const powerError = ref("");

const activeCard = computed(() =>
  systemCards.value.find(card => card.value === selectedValue.value) ??
  systemCards.value[0]
);
const activeMenu = computed(() => activeCard.value ? cardMenu(activeCard.value) : []);
const canAddMore = computed(() => props.canAdd || canReceiveNew.value);
const hasModalOpen = computed(() =>
  !!addStep.value || !!powerAction.value || showDefaultBoot.value ||
  (!!dialog.value && dialog.value.targetKey === selectedValue.value) || showLan.value || !!document.querySelector(".ant-modal-wrap:not([style*='display: none'])")
);
const highlightedCanStart = computed(() => {
  const card = activeCard.value;
  return !!card && !locked.value && !powerBusy.value && cardCanStart(card) && !cardLoading(card);
});

function cardLoading(card: SystemCardModel) {
  return (bootLocked.value && boot.value?.key === card.value && boot.value.phase !== "uncertain") ||
    autoStartId.value === card.value ||
    (card.value === systemId.value && !inspected.value && (pending.value === "start" || (pending.value === "status" && !desktop.value)));
}

function highlightCard(card: SystemCardModel) {
  if (locked.value) return;
  selectSystem(card.value);
}

function handleCardSlotClick(event: MouseEvent, card: SystemCardModel) {
  const target = event.target instanceof Element ? event.target : null;
  if (target?.closest("button, a, .ant-dropdown")) return;
  highlightCard(card);
}

function startHighlighted() {
  const card = activeCard.value;
  if (!card || !highlightedCanStart.value) return;
  startCard(card);
}

function openActiveInfo() {
  const card = activeCard.value;
  if (!card || locked.value || !activeMenu.value.some(item => item.key === "info" && !item.disabled)) return;
  void readMenuState(card);
  openPanel(card, "info");
}

const moreOpen = ref(false);
function popupContainer(node: HTMLElement) {
  return node.parentElement || document.body;
}
function chooseMore(key: SystemAction) {
  const card = activeCard.value;
  moreOpen.value = false;
  if (!card || locked.value) return;
  const item = activeMenu.value.find(entry => entry.key === key);
  if (!item || item.disabled) return;
  void readMenuState(card);
  openPanel(card, key);
}

function handleSelectorKey(event: KeyboardEvent) {
  if (event.key !== "Enter" || event.defaultPrevented || locked.value || powerBusy.value || hasModalOpen.value || moreOpen.value) return;
  if (document.querySelector(".ant-dropdown:not(.ant-dropdown-hidden), .ant-select-dropdown:not(.ant-select-dropdown-hidden)")) return;
  const target = event.target instanceof Element ? event.target : null;
  if (target?.closest("button, a, input, textarea, select, [role='menu'], [role='dialog']")) return;
  event.preventDefault();
  startHighlighted();
}

function openPowerConfirm(action: "reboot" | "shutdown") {
  if (locked.value || powerBusy.value) return;
  powerError.value = "";
  powerAction.value = action;
}

async function confirmPower() {
  const action = powerAction.value;
  if (!action || powerBusy.value || locked.value) return;
  powerBusy.value = true;
  powerError.value = "";
  try {
    const result = await props.runtime[action]();
    if (!result.ok) {
      powerError.value = result.message || (action === "reboot" ? "重启请求未完成。" : "关机请求未完成。");
      powerAction.value = undefined;
      return;
    }
    powerAction.value = undefined;
  } catch (cause) {
    powerError.value = cause instanceof Error && cause.message
      ? cause.message
      : (action === "reboot" ? "重启请求异常，请稍后重试。" : "关机请求异常，请稍后重试。");
    powerAction.value = undefined;
  } finally {
    powerBusy.value = false;
  }
}

watch(locked, value => {
  if (value) {
    moreOpen.value = false;
    if (!powerBusy.value) powerAction.value = undefined;
  }
});

onMounted(() => window.addEventListener("keydown", handleSelectorKey));
onBeforeUnmount(() => window.removeEventListener("keydown", handleSelectorKey));
</script>

<template>
  <header class="selector-topbar">
    <div class="selector-brand">
      <span class="selector-logo" aria-hidden="true">
        <svg viewBox="0 0 48 44" width="44" height="40" fill="none">
          <path d="M24 3 43 13.8v15.8L24 40 5 29.6V13.8L24 3Z" fill="#2493ff" />
          <path d="M5 13.8 24 24.4 43 13.8" stroke="#fff" stroke-opacity=".55" stroke-width="2.4" />
          <path d="M14 16.5h20l-4-5h-12l-4 5Zm-2 5 12 6.8 12-6.8" stroke="#fff" stroke-width="3" stroke-linecap="round" stroke-linejoin="round" />
        </svg>
      </span>
      <div class="selector-brand-copy">
        <strong>云桌面系统</strong>
        <span>CloudOS 启动选单</span>
      </div>
    </div>
    <p class="selector-hint">
      <InfoCircleFilled />
      <span>请选择要启动的系统镜像，按 Enter 键或点击启动按钮进入</span>
    </p>
    <div class="selector-device-meta" aria-label="设备信息">
      <span><DesktopOutlined /> <small>主机</small> {{ hostname || "本机终端" }}</span>
      <span><GlobalOutlined /> CloudOS</span>
    </div>
  </header>
  <DefaultBootSettings :model="model" />

  <section class="selector-main" aria-labelledby="desktop-title">
    <div class="selector-section-head">
      <h1 id="desktop-title"><span class="selector-title-bar" aria-hidden="true" />启动桌面</h1>
      <p class="selector-subtitle">选择操作系统</p>
      <span class="selector-count">共 {{ systemCards.length }} 个镜像</span>
    </div>

  <template v-if="showGrid">
    <a-row :gutter="[20, 20]" class="system-grid" role="list" aria-label="系统选单">
      <a-col v-for="card in systemCards" :key="card.value" :xs="24" :sm="12" :lg="8" :xl="6" role="listitem">
        <div class="selector-card-slot" @click="handleCardSlotClick($event, card)">
          <SystemCardView :card="card" :items="cardMenu(card)" :locked="locked" :can-start="cardCanStart(card)" :start-reason="startReason(card)"
            :selected="activeCard?.value === card.value" :loading="cardLoading(card)"
            @select="highlightCard(card)" @start="startCard(card)" @warm="warmCard(card)" @menu-open="readMenuState(card)" @action="openPanel(card, $event)" />
        </div>
      </a-col>
      <a-col v-if="canAddMore" :xs="24" :sm="12" :lg="8" :xl="6" class="selector-add-col">
        <button type="button" class="selector-more-card" data-action="add-system-home" aria-label="添加系统" title="添加系统" :disabled="locked" @click="chooseAddSource">
          <span class="selector-more-plus"><PlusOutlined /></span>
          <strong>更多镜像</strong>
        </button>
      </a-col>
    </a-row>
    <div v-if="activeCard" class="selector-card-tools">
      <a-button class="selector-pill" :disabled="locked || !activeMenu.some(item => item.key === 'info' && !item.disabled)" data-selector-action="info" @click="openActiveInfo">
        <template #icon><InfoCircleOutlined /></template>镜像信息
      </a-button>
      <a-dropdown v-model:open="moreOpen" :trigger="['click']" :disabled="locked" placement="bottomLeft" :get-popup-container="popupContainer">
        <a-button class="selector-pill" data-selector-more :disabled="locked" aria-haspopup="menu" :aria-expanded="moreOpen">
          <template #icon><SettingOutlined /></template>更多操作<DownOutlined class="selector-more-arrow" />
        </a-button>
        <template #overlay>
          <div data-selector-more-menu>
            <a-menu v-if="activeMenu.length" class="system-menu selector-more-menu" @click="({ key }) => chooseMore(key as SystemAction)">
              <a-menu-item v-for="item in activeMenu" :key="item.key" :disabled="item.disabled" :title="item.reason">
                {{ item.label }}<small v-if="item.disabled && item.reason" class="selector-more-reason"> · {{ item.reason }}</small>
              </a-menu-item>
            </a-menu>
            <div v-else class="selector-more-empty">暂无可用操作</div>
          </div>
        </template>
      </a-dropdown>
    </div>
    <InstanceStartPanel v-if="boot && inspected && boot.key === selectedValue" :name="inspected.name" :mode="boot.mode" :message="boot.message"
      :failed="boot.phase === 'failed' || boot.phase === 'uncertain'" :needs-recovery="boot.phase === 'recovery'" :locked="locked" @recover="recoverP3" />
  </template>
  <template v-else>
    <div class="selector-empty-panel">
      <p>未找到本地系统</p>
      <a-button v-if="canAddMore" type="primary" data-action="add-system-home" aria-label="添加系统" title="添加系统" :disabled="locked" @click="chooseAddSource">
        <template #icon><PlusOutlined /></template>添加系统
      </a-button>
    </div>
  </template>
  </section>

  <div class="selector-bottom-zone">
    <a-alert v-if="powerError" type="error" show-icon closable class="selector-power-error" :message="powerError" @close="powerError = ''" />
    <nav class="selector-dock" aria-label="电源与系统操作">
      <div class="selector-dock-item">
        <button type="button" class="selector-dock-button is-primary" data-selector-action="start" :disabled="!highlightedCanStart" aria-label="启动" @click="startHighlighted">
          <PoweroffOutlined />
        </button>
        <span>启动</span>
      </div>
      <span class="selector-dock-divider" aria-hidden="true" />
      <div class="selector-dock-item">
        <button type="button" class="selector-dock-button" data-selector-action="reboot" :disabled="locked || powerBusy" aria-label="重启" @click="openPowerConfirm('reboot')">
          <ReloadOutlined />
        </button>
        <span>重启</span>
      </div>
      <span class="selector-dock-divider" aria-hidden="true" />
      <div class="selector-dock-item">
        <button type="button" class="selector-dock-button" data-selector-action="settings" :disabled="locked || powerBusy || !supports('default-boot-status')" aria-label="设置" title="默认启动设置" @click="openDefaultBoot">
          <SettingOutlined />
        </button>
        <span>设置</span>
      </div>
      <span class="selector-dock-divider" aria-hidden="true" />
      <div class="selector-dock-item">
        <button type="button" class="selector-dock-button" data-selector-action="shutdown" :disabled="locked || powerBusy" aria-label="关机" @click="openPowerConfirm('shutdown')">
          <PoweroffOutlined />
        </button>
        <span>关机</span>
      </div>
    </nav>
  </div>

  <a-modal v-if="powerAction" :open="true" centered :title="powerAction === 'reboot' ? '确认重启' : '确认关机'" :width="440" :footer="null" :get-container="false"
    wrap-class-name="system-dialog selector-power-dialog" :mask-closable="!powerBusy" @cancel="!powerBusy && (powerAction = undefined)">
    <p class="selector-power-copy">
      {{ powerAction === "reboot" ? "重启将中断本机当前所有未保存的工作。若当前存在已安排的一次性启动项，重启可能直接进入该系统。" : "关机前请确认其他系统中没有正在写入的数据。确定现在关闭 CloudOS 终端吗？" }}
    </p>
    <div class="selector-power-actions">
      <a-button :disabled="powerBusy" data-selector-cancel @click="powerAction = undefined">取消</a-button>
      <a-button type="primary" danger :loading="powerBusy" :disabled="powerBusy" data-selector-action="confirm-power" @click="confirmPower">
        {{ powerAction === "reboot" ? "确认重启" : "确认关机" }}
      </a-button>
    </div>
  </a-modal>

  <a-alert v-if="importError" type="error" show-icon :message="`无法读取已导入的系统：${importError}`" />
  <a-alert v-if="pendingOperation" type="warning" show-icon class="pending-recovery" message="未完成的映像事务">
    <template #description>
      <p>{{ recoveryHints[pendingOperation.kind] }}实例：<code>{{ pendingOperation.instanceId }}</code></p>
      <template v-if="props.canRecover">
        <a-checkbox v-model:checked="confirmRecovery" :disabled="recovering" data-action="confirm-pool-recover">确认继续这项事务</a-checkbox>
        <div><a-button type="primary" data-action="pool-recover" :loading="recovering" :disabled="recovering || !confirmRecovery" @click="recoverPending">恢复未决事务</a-button></div>
        <p v-if="recovering" class="hint" role="status">正在恢复，请勿关机或重复操作。</p>
        <a-alert v-if="recoverError" type="error" show-icon :message="recoverError" />
      </template>
    </template>
  </a-alert>
  <a-alert v-if="recoverNotice" type="success" show-icon closable :message="recoverNotice" @close="recoverNotice = ''" />
  <a-alert v-if="addNotice" :type="typeof addNotice === 'string' ? 'success' : 'warning'" show-icon closable
    :message="typeof addNotice === 'string' ? addNotice : addNotice.warning" @close="addNotice = ''" />
  <a-modal v-if="addStep" open centered :title="addStep === 'source' ? '添加系统' : '通过移动盘导入'" :footer="null" :width="680" :get-container="false"
    wrap-class-name="system-dialog add-system-dialog" @cancel="addStep = undefined">
    <div v-if="addStep === 'source'" class="add-source">
      <p>从哪里添加系统？</p>
      <IconChoices v-model="addSource" label="添加系统来源" :choices="sourceChoices" :disabled="locked" />
      <div class="add-source-actions">
        <a-button data-action="add-source-cancel" @click="addStep = undefined">取消</a-button>
        <a-button type="primary" data-action="add-source-next" :disabled="!canContinueAdd" @click="continueAdd">下一步</a-button>
      </div>
    </div>
    <AddSystemPanel v-else-if="props.canAdd" @added="systemAdded" @close="addStep = 'source'" />
  </a-modal>
</template>

<style scoped>
h1, h2, p { margin: 0; }
.hint { color: var(--muted); overflow-wrap: anywhere; }
.pending-recovery :deep(.ant-alert-description) { display: grid; gap: 8px; }
.pending-recovery p { margin: 0; }
.add-source { display: grid; gap: 16px; padding-top: 8px; }
.add-source-actions { display: flex; justify-content: flex-end; gap: 8px; padding-top: 14px; border-top: 1px solid #edf0f5; }
.selector-topbar {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto minmax(0, 1fr);
  align-items: center;
  gap: 24px;
  padding: 4px 2px 18px;
}
.selector-brand { display: flex; align-items: center; gap: 12px; }
.selector-logo { display: grid; place-items: center; filter: drop-shadow(0 4px 10px rgba(29, 140, 248, 0.22)); }
.selector-brand-copy { display: grid; gap: 2px; }
.selector-brand-copy strong { font-size: 1.4rem; font-weight: 700; letter-spacing: 0.02em; color: #152238; }
.selector-brand-copy span { color: #7b8ba1; font-size: 0.78rem; letter-spacing: 0.08em; }
.selector-hint {
  display: flex;
  align-items: center;
  gap: 9px;
  max-width: 560px;
  padding: 9px 20px;
  border-radius: 999px;
  background: rgba(255, 255, 255, 0.62);
  box-shadow: 0 4px 18px rgba(59, 130, 246, 0.06);
  color: #23344d;
  font-size: 0.86rem;
  backdrop-filter: blur(8px);
}
.selector-hint :deep(.anticon) { color: #1d8cf8; font-size: 1.05rem; flex-shrink: 0; }
.selector-device-meta { justify-self: end; display: grid; gap: 5px; padding-left: 18px; border-left: 1px solid rgba(100, 116, 139, 0.35); color: #2b3b52; font-size: 0.82rem; text-align: right; }
.selector-device-meta span { display: flex; align-items: center; justify-content: flex-end; gap: 7px; }
.selector-device-meta small { color: #64748b; font-size: inherit; }
.selector-main { position: relative; z-index: 1; }
.selector-section-head { display: flex; align-items: center; gap: 14px; margin-bottom: 20px; }
.selector-section-head h1 { display: flex; align-items: center; gap: 11px; font-size: 1.45rem; font-weight: 700; color: #152238; }
.selector-title-bar { display: inline-block; width: 4px; height: 24px; border-radius: 4px; background: #1d8cf8; }
.selector-subtitle { color: #64748b; font-size: 0.92rem; }
.selector-count { margin-left: auto; color: #334155; font-size: 0.95rem; }
.system-grid { margin: 0; align-items: stretch; }
.selector-card-slot { height: 100%; }
.selector-card-slot :deep(.system-card) { min-height: 245px; }
.selector-add-col { display: flex; }
.selector-more-card {
  flex: 1;
  min-height: 245px;
  display: grid;
  place-content: center;
  justify-items: center;
  gap: 16px;
  border: 1px solid rgba(255, 255, 255, 0.7);
  border-radius: 14px;
  background: rgba(255, 255, 255, 0.24);
  color: #3a4b63;
  font: inherit;
  cursor: pointer;
  transition: background 0.2s, border-color 0.2s;
}
.selector-more-card:hover:not(:disabled) { background: rgba(255, 255, 255, 0.48); border-color: rgba(29, 140, 248, 0.35); }
.selector-more-card:disabled { cursor: not-allowed; opacity: 0.55; }
.selector-more-card:focus-visible { outline: 2px solid #1d8cf8; outline-offset: 3px; }
.selector-more-card strong { font-size: 0.98rem; font-weight: 500; }
.selector-more-plus { display: grid; place-items: center; width: 46px; height: 46px; border-radius: 50%; background: rgba(148, 163, 184, 0.22); color: #475569; font-size: 1.2rem; }
.selector-card-tools { display: flex; align-items: center; gap: 12px; margin-top: 16px; }
.selector-pill.ant-btn { height: 40px; padding: 0 18px; border: 0; border-radius: 999px; background: rgba(255, 255, 255, 0.78); color: #1e293b; box-shadow: 0 4px 14px rgba(30, 64, 120, 0.07); backdrop-filter: blur(8px); }
.selector-pill.ant-btn:hover:not(:disabled) { background: #fff; color: #1677ff; }
.selector-more-arrow { margin-left: 4px; font-size: 0.72rem; }
.selector-more-reason { color: #64748b; }
.selector-more-empty { padding: 10px 14px; border-radius: 8px; background: #fff; color: #64748b; box-shadow: 0 6px 18px rgba(15, 23, 42, 0.12); font-size: 13px; }
.selector-bottom-zone {
  position: fixed;
  left: 50%;
  bottom: 22px;
  z-index: 15;
  transform: translateX(-50%);
  display: grid;
  justify-items: center;
  gap: 12px;
  width: max-content;
  max-width: calc(100vw - 32px);
  padding: 14px 32px 12px;
  border-radius: 28px;
  background: rgba(236, 245, 255, 0.78);
  box-shadow: 0 8px 30px rgba(29, 120, 235, 0.08);
  backdrop-filter: blur(12px);
}
.selector-power-error { width: min(100%, 560px); border-radius: 10px; text-align: left; }
.selector-dock { display: flex; align-items: center; justify-content: center; gap: clamp(16px, 3.5vw, 34px); }
.selector-dock-item { display: grid; justify-items: center; gap: 9px; color: #24324a; font-size: 0.88rem; font-weight: 500; }
.selector-dock-button {
  display: grid;
  place-items: center;
  width: 62px;
  height: 62px;
  padding: 0;
  border: 0;
  border-radius: 50%;
  background: rgba(255, 255, 255, 0.92);
  box-shadow: 0 6px 20px rgba(37, 99, 235, 0.1);
  color: #25344d;
  font-size: 1.5rem;
  cursor: pointer;
  transition: transform 0.15s, box-shadow 0.15s, background 0.15s;
}
.selector-dock-button.is-primary { background: linear-gradient(135deg, #2c9cff, #1677ff); color: #fff; box-shadow: 0 8px 22px rgba(22, 119, 255, 0.34); }
.selector-dock-button:hover:not(:disabled) { transform: translateY(-2px); box-shadow: 0 10px 26px rgba(37, 99, 235, 0.18); }
.selector-dock-button:disabled { color: rgba(37, 52, 77, 0.28); cursor: not-allowed; box-shadow: none; }
.selector-dock-button.is-primary:disabled { background: rgba(22, 119, 255, 0.28); color: rgba(255, 255, 255, 0.8); }
.selector-dock-button:focus-visible { outline: 3px solid rgba(22, 119, 255, 0.4); outline-offset: 3px; }
.selector-dock-divider { width: 1px; height: 42px; background: rgba(100, 116, 139, 0.2); }
.selector-empty-panel { display: grid; justify-items: start; gap: 14px; padding: 32px 0; color: #334155; }
.selector-power-copy { margin: 0; color: #334155; line-height: 1.7; }
.selector-power-actions { display: flex; justify-content: flex-end; gap: 10px; margin-top: 22px; }

@media (max-width: 1080px) {
  .selector-topbar { grid-template-columns: 1fr auto; }
  .selector-hint { grid-column: 1 / -1; grid-row: 2; justify-self: start; max-width: 100%; }
}
@media (max-width: 640px) {
  .selector-topbar { gap: 12px; }
  .selector-device-meta { font-size: 0.75rem; }
  .selector-section-head { flex-wrap: wrap; gap: 8px 12px; }
  .selector-subtitle { display: none; }
  .selector-count { font-size: 0.85rem; }
  .selector-dock { gap: 14px; }
  .selector-dock-divider { display: none; }
  .selector-dock-button { width: 52px; height: 52px; font-size: 1.25rem; }
}
</style>
