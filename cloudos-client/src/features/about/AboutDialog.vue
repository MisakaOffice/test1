<script setup lang="ts">
import { Button as AButton, Modal as AModal } from "ant-design-vue";
import pkg from "../../../package.json";
import { DEVELOPER_LINKS } from "../../contracts/about";

defineProps<{ open: boolean }>();
const emit = defineEmits<{ "update:open": [open: boolean] }>();

async function openDeveloper(url: string): Promise<void> {
  const bridge = typeof window === "undefined" ? undefined : window.cloudosMaintenance?.openDeveloper;
  try {
    if (typeof bridge === "function") {
      await bridge(url);
      return;
    }
  } catch {
    // 桥接失败时退回到浏览器打开方式。
  }
  window.open(url, "_blank", "noopener,noreferrer");
}
</script>

<template>
  <a-modal :open="open" centered title="关于 CloudOS" :width="460" :footer="null" :get-container="false" @cancel="emit('update:open', false)">
    <div class="about-body" data-testid="about-panel">
      <header class="about-header">
        <p class="about-eyebrow">OpenTCI</p>
        <h3>CloudOS</h3>
        <p class="about-desc">云桌面本地启动选单与系统维护客户端</p>
      </header>
      <dl class="about-details">
        <div class="about-row">
          <dt>版本号</dt>
          <dd class="about-version">
            <span data-testid="cloudos-version">v{{ pkg.version }}</span>
            <!-- 检查更新功能暂未实现，仅展示按钮 -->
            <a-button size="small" data-action="cloudos-check-update">检查更新</a-button>
          </dd>
        </div>
        <div class="about-row">
          <dt>开发者</dt>
          <dd>
            <a :href="DEVELOPER_LINKS[0].url" class="developer-link" data-developer="JiuXIa2025" @click.prevent="openDeveloper(DEVELOPER_LINKS[0].url)">{{ DEVELOPER_LINKS[0].name }}</a><span class="developer-and"> and </span><a :href="DEVELOPER_LINKS[1].url" class="developer-link" data-developer="MatrixClassTeam" @click.prevent="openDeveloper(DEVELOPER_LINKS[1].url)">{{ DEVELOPER_LINKS[1].name }}</a>
          </dd>
        </div>
      </dl>
      <div class="about-footer">
        <a-button data-action="close-about" @click="emit('update:open', false)">关闭</a-button>
      </div>
    </div>
  </a-modal>
</template>

<style scoped>
.about-body { display: grid; gap: 18px; padding-top: 4px; color: rgba(0, 0, 0, 0.88); }
.about-header { display: grid; gap: 4px; }
.about-header h3, .about-header p, .about-details dd { margin: 0; }
.about-header h3 { font-size: 22px; font-weight: 600; }
.about-eyebrow { color: #1677ff; font-size: 12px; font-weight: 600; letter-spacing: .12em; }
.about-desc, .about-details dt, .developer-and { color: rgba(0, 0, 0, 0.55); font-size: 13px; }
.about-details { display: grid; gap: 12px; margin: 0; }
.about-row { display: grid; grid-template-columns: 68px minmax(0, 1fr); align-items: center; gap: 12px; }
.about-version { display: flex; align-items: center; gap: 14px; font-weight: 600; }
.developer-link { font-weight: 500; cursor: pointer; }
.about-footer { display: flex; justify-content: flex-end; }
</style>
