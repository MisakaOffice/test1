<script setup lang="ts">
import { computed } from "vue";
import { Alert as AAlert, Button as AButton, Modal as AModal, Spin as ASpin, Tag as ATag } from "ant-design-vue";
import { CheckCircleOutlined, DesktopOutlined, ReloadOutlined, WindowsOutlined } from "@ant-design/icons-vue";
import type { DesktopModel } from "./useDesktop";

const view = defineProps<{ model: DesktopModel }>();
const {
  showDefaultBoot, defaultBoot, defaultBootLoading, defaultBootBusy, defaultBootError, defaultBootNotice,
  defaultBootCandidates, closeDefaultBoot, loadDefaultBoot, setDefaultBoot, clearDefaultBoot, locked, supports
} = view.model;
const countdownSeconds = computed(() => Math.max(1, Math.ceil((defaultBoot.value?.timeoutMs ?? 3000) / 1000)));
</script>

<template>
  <a-modal v-if="showDefaultBoot" :open="showDefaultBoot" title="设置" centered :footer="null" :width="700" :get-container="false"
    wrap-class-name="system-dialog default-boot-dialog" :mask-closable="!defaultBootBusy" @cancel="closeDefaultBoot">
    <div class="default-boot-head">
      <div>
        <h3>默认启动系统</h3>
        <p>重启后将由 UEFI 直接启动所选系统，无需进入 CloudOS 选单。启动前显示 {{ countdownSeconds }} 秒倒计时，按 HOME 可返回 CloudOS。</p>
      </div>
      <a-button data-action="default-boot-refresh" :loading="defaultBootLoading" :disabled="locked || !!defaultBootBusy" @click="loadDefaultBoot">
        <template #icon><ReloadOutlined /></template>刷新
      </a-button>
    </div>
    <a-alert v-if="defaultBoot?.reason" type="warning" show-icon :message="defaultBoot.reason" />
    <a-alert v-else-if="defaultBoot?.configured && defaultBoot.selectorReady === false" type="warning" show-icon
      message="默认启动选择器尚未就绪，请重新保存默认启动设置或更新 CloudOS 运行时。" />
    <a-alert v-if="defaultBootError" type="error" show-icon :message="defaultBootError" />
    <a-alert v-else-if="defaultBootNotice" type="success" show-icon :message="defaultBootNotice" />
    <p v-if="defaultBootLoading && !defaultBoot" role="status"><a-spin size="small" /> 正在读取默认启动配置…</p>
    <template v-else>
      <div class="default-boot-current">
        <span>当前状态</span>
        <template v-if="defaultBoot?.configured">
          <a-tag color="blue"><CheckCircleOutlined /> 已设置</a-tag>
          <strong>{{ defaultBoot.label || defaultBoot.instanceId }}</strong>
          <span class="default-boot-meta">{{ defaultBoot.kind === "windows" ? "Windows" : "Linux" }} · {{ (defaultBoot.slot || "").toUpperCase() }} · {{ defaultBoot.mode === "persist" ? "不还原" : "还原" }}</span>
          <a-button danger size="small" data-action="default-boot-clear" :loading="defaultBootBusy === 'clear'" :disabled="locked || !!defaultBootBusy" @click="clearDefaultBoot">取消默认启动</a-button>
        </template>
        <span v-else class="default-boot-meta">未设置（重启后进入 CloudOS 系统选单）</span>
      </div>
      <div v-if="defaultBootCandidates.length" class="default-boot-list">
        <article v-for="candidate in defaultBootCandidates" :key="candidate.item.instanceId" class="default-boot-item">
          <div class="default-boot-icon">
            <WindowsOutlined v-if="candidate.kind === 'windows'" />
            <DesktopOutlined v-else />
          </div>
          <div class="default-boot-info">
            <div class="default-boot-name">
              <strong>{{ candidate.item.name }}</strong>
              <a-tag>{{ candidate.kind === "windows" ? "Windows" : candidate.kind === "linux" ? "Linux" : candidate.item.osType }}</a-tag>
              <a-tag v-if="candidate.current" color="blue">默认启动</a-tag>
            </div>
            <span class="default-boot-meta">{{ candidate.item.version }} · {{ candidate.item.defaultSlot || "V0" }} · {{ (candidate.item.defaultMode ?? "restore") === "persist" ? "不还原" : "还原" }}</span>
            <span v-if="candidate.reason" class="default-boot-reason">{{ candidate.reason }}</span>
          </div>
          <a-button type="primary" data-action="default-boot-set" :loading="defaultBootBusy === candidate.item.instanceId"
            :disabled="locked || !!defaultBootBusy || !candidate.available || candidate.current || !supports('default-boot-set')"
            @click="setDefaultBoot(candidate)">
            {{ candidate.current ? "当前默认" : "设为默认" }}
          </a-button>
        </article>
      </div>
      <p v-else class="default-boot-meta">暂无可直接启动的系统。请先导入或安装 Windows / Linux 系统。</p>
    </template>
  </a-modal>
</template>

<style scoped>
.default-boot-head { display: flex; align-items: flex-start; justify-content: space-between; gap: 16px; }
.default-boot-head h3 { margin: 0 0 4px; font-size: 16px; }
.default-boot-head p { margin: 0; color: rgba(0, 0, 0, 0.55); }
.default-boot-current { display: flex; flex-wrap: wrap; align-items: center; gap: 8px 10px; padding: 12px 14px; border: 1px solid #f0f0f0; border-radius: 10px; background: #fafafa; }
.default-boot-current > span:first-child { color: rgba(0, 0, 0, 0.55); }
.default-boot-list { display: grid; gap: 10px; }
.default-boot-item { display: grid; grid-template-columns: auto minmax(0, 1fr) auto; align-items: center; gap: 12px; padding: 12px 14px; border: 1px solid #f0f0f0; border-radius: 10px; background: #fff; }
.default-boot-icon { display: grid; place-items: center; width: 38px; height: 38px; border-radius: 9px; color: #1677ff; background: #e6f4ff; font-size: 20px; }
.default-boot-info { display: grid; gap: 3px; min-width: 0; }
.default-boot-name { display: flex; flex-wrap: wrap; align-items: center; gap: 6px; }
.default-boot-name strong { overflow: hidden; text-overflow: ellipsis; white-space: nowrap; }
.default-boot-meta { color: rgba(0, 0, 0, 0.55); font-size: 12px; }
.default-boot-reason { color: #d46b08; font-size: 12px; }
</style>
