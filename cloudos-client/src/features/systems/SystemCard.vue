<script setup lang="ts">
import { computed, ref, useId, watch } from "vue";
import {
  CloudSyncOutlined, ClusterOutlined, DatabaseOutlined, DeleteOutlined, DeploymentUnitOutlined,
  DesktopOutlined, EditOutlined, ExportOutlined, HddOutlined, HistoryOutlined, ImportOutlined, InfoCircleOutlined,
  MergeCellsOutlined, PoweroffOutlined, RollbackOutlined, SyncOutlined, WindowsOutlined
} from "@ant-design/icons-vue";
import {
  Button as AButton, Card as ACard, Dropdown as ADropdown, Menu as AMenu, MenuDivider as AMenuDivider,
  MenuItem as AMenuItem, Space as ASpace, Tag as ATag
} from "ant-design-vue";
import type { SystemAction, SystemCardModel, systemMenu } from "./system-menu";
import linuxPaths from "./linux-icon-paths.json";

const props = defineProps<{
  card: SystemCardModel;
  items: ReturnType<typeof systemMenu>;
  locked: boolean;
  canStart: boolean;
  loading: boolean;
  startReason?: string;
}>();
const emit = defineEmits<{ start: []; warm: []; action: [key: SystemAction]; menuOpen: [] }>();

const osType = computed(() => props.card.osType.toLowerCase());
const osTypes = {
  windows: { label: "Windows", icon: WindowsOutlined, color: "blue" },
  linux: { label: "Linux", icon: null, color: "default" },
  other: { label: "其他", icon: HddOutlined, color: "default" }
};
const appearance = computed(() => osTypes[osType.value as keyof typeof osTypes] ?? {
  label: props.card.osType, icon: DesktopOutlined, color: "default"
});
const distributions = [
  { match: /ubuntu/, label: "Ubuntu", path: linuxPaths.ubuntu, color: "#e95420" },
  { match: /debian/, label: "Debian", path: linuxPaths.debian, color: "#a80030" },
  { match: /deepin|深度操作系统|深度系统/, label: "Deepin", path: linuxPaths.deepin, color: "#007cff" },
  { match: /fedora/, label: "Fedora", path: linuxPaths.fedora, color: "#294172" },
  { match: /archlinux|\barch\b/, label: "Arch Linux", path: linuxPaths.archlinux, color: "#167eb3" },
  { match: /linuxmint|\bmint\b/, label: "Linux Mint", path: linuxPaths.linuxmint, color: "#508a35" },
  { match: /centos/, label: "CentOS", path: linuxPaths.centos, color: "#932279" },
  { match: /rockylinux|\brocky\b/, label: "Rocky Linux", path: linuxPaths.rockylinux, color: "#108566" },
  { match: /opensuse/, label: "openSUSE", path: linuxPaths.opensuse, color: "#458c28" },
  { match: /red ?hat|\brhel\b/, label: "Red Hat", path: linuxPaths.redhat, color: "#d40000" },
  { match: /kalilinux|\bkali\b/, label: "Kali Linux", path: linuxPaths.kalilinux, color: "#557c94" },
  { match: /manjaro/, label: "Manjaro", path: linuxPaths.manjaro, color: "#14875d" },
  { match: /alpinelinux|\balpine\b/, label: "Alpine Linux", path: linuxPaths.alpinelinux, color: "#0d597f" }
];
const linuxIcon = computed(() => {
  if (osType.value !== "linux") return;
  for (const field of [props.card.name, props.card.version]) {
    if (!field) continue;
    const normalized = field.toLowerCase().replace(/[\s_\d.-]+/g, " ");
    const icon = distributions.find(({ match }) => match.test(normalized));
    if (icon) return icon;
  }
  return { label: "Linux", path: linuxPaths.linux, color: "#262626" };
});

const actionIcons = {
  info: InfoCircleOutlined, boot: RollbackOutlined, snapshots: HistoryOutlined, datadisk: HddOutlined,
  images: ClusterOutlined, export: ExportOutlined, import: ImportOutlined, incremental: SyncOutlined,
  deploy: DeploymentUnitOutlined, storage: DatabaseOutlined, rename: EditOutlined, delete: DeleteOutlined,
  merge: MergeCellsOutlined, "update-mode": CloudSyncOutlined
};
const edit = ref<HTMLButtonElement>();
const menuId = useId();
const open = ref(false);
const menuHeight = ref(0);
const startDisabled = computed(() => props.locked || props.loading || !props.canStart);

function changeOpen(visible: boolean) {
  open.value = visible && !props.locked;
  if (!open.value || !edit.value) return;
  const bounds = edit.value.getBoundingClientRect();
  menuHeight.value = Math.max(bounds.top, window.innerHeight - bounds.bottom) - 12;
  emit("menuOpen");
}

function closeMenu() {
  open.value = false;
  edit.value?.focus({ preventScroll: true });
}

function choose(key: SystemAction) {
  if (!open.value || props.locked || !props.items.some(item => item.key === key && !item.disabled)) return;
  closeMenu();
  emit("action", key);
}

function enabledItems(menu: HTMLElement | null) {
  return Array.from(menu?.querySelectorAll<HTMLElement>('[data-system-menu-item]:not([aria-disabled="true"])') ?? []);
}

watch(() => props.locked, locked => {
  if (locked) open.value = false;
});
watch([open, () => props.items], ([visible], _, onCleanup) => {
  if (!visible) return;
  let frame = requestAnimationFrame(focusMenu);
  function focusMenu() {
    const menu = document.getElementById(menuId);
    if (menu?.closest<HTMLElement>(".ant-dropdown")?.style.display === "none") {
      frame = requestAnimationFrame(focusMenu);
      return;
    }
    const items = enabledItems(menu);
    if (!items.some(item => item === document.activeElement)) {
      (items[0] ?? edit.value)?.focus({ preventScroll: true });
    }
  }
  onCleanup(() => cancelAnimationFrame(frame));
}, { flush: "post" });

function handleKey(event: KeyboardEvent) {
  if (!open.value) return;
  if (event.key === "Tab" || event.key === "Escape") {
    if (event.key === "Escape") event.preventDefault();
    closeMenu();
    return;
  }
  const items = enabledItems(document.getElementById(menuId));
  const index = items.findIndex(item => item === event.target);
  if (index < 0) return;
  if (event.key === "ArrowDown" || event.key === "ArrowUp") {
    event.preventDefault();
    const step = event.key === "ArrowDown" ? 1 : -1;
    items[(index + step + items.length) % items.length].focus();
  } else if (event.key === "Enter" || event.key === " ") {
    event.preventDefault();
    event.stopPropagation();
    items[index].click();
  }
}
</script>

<template>
  <a-card class="system-card" :data-system-card="card.value">
    <a-dropdown :trigger="['click']" :disabled="locked" :open="open" placement="bottomRight" destroy-popup-on-hide @open-change="changeOpen">
      <button
        ref="edit" type="button" class="system-edit-badge" :data-system-menu="card.value" :disabled="locked"
        :aria-label="`编辑 ${card.name}`" aria-haspopup="menu" :aria-expanded="open" :aria-controls="open ? menuId : undefined"
        @keydown="handleKey"
      >
        <EditOutlined />
      </button>
      <template #overlay>
        <a-menu :id="menuId" class="system-menu" :style="{ maxHeight: `min(${menuHeight}px, 75vh)` }" @keydown.capture="handleKey">
          <a-menu-item v-if="!items.length" key="empty" disabled>暂无可用操作</a-menu-item>
          <template v-for="item in items" :key="item.key">
            <a-menu-divider v-if="item.divider" :key="`divider-${item.key}`" role="separator" />
            <a-menu-item
              v-bind="{ key: item.key }" :data-system-menu-item="item.key" :disabled="item.disabled" :danger="item.key === 'delete'"
              :title="item.reason" @click="choose(item.key)"
            >
              <template #icon><component :is="actionIcons[item.key]" /></template>
              {{ item.label }}
              <small v-if="item.disabled" class="menu-reason">{{ item.reason || "暂不可用" }}</small>
            </a-menu-item>
          </template>
        </a-menu>
      </template>
    </a-dropdown>
    <div class="system-card-body">
      <span class="system-icon" :class="`system-icon-${osType}`" :style="linuxIcon && { color: linuxIcon.color }">
        <svg v-if="linuxIcon" viewBox="0 0 24 24" width="1em" height="1em" fill="currentColor" role="img" :aria-label="linuxIcon.label">
          <path :d="linuxIcon.path" />
        </svg>
        <component v-else :is="appearance.icon" />
      </span>
      <strong class="system-name" :title="card.name">{{ card.name }}</strong>
      <a-space :size="4" class="system-tags">
        <a-tag :color="appearance.color" :style="linuxIcon && { color: linuxIcon.color }" :bordered="false">{{ appearance.label }}</a-tag>
        <a-tag v-if="card.version" :title="card.version" :bordered="false">{{ card.version }}</a-tag>
      </a-space>
      <div class="system-actions">
        <a-button
          type="primary" class="system-start" block :data-system-start="card.value" :disabled="startDisabled" :loading="loading"
          @mouseenter="!startDisabled && emit('warm')" @focus="!startDisabled && emit('warm')" @click="!startDisabled && emit('start')"
        >
          <template #icon><PoweroffOutlined /></template>启动系统
        </a-button>
        <small v-if="!canStart && !loading && (!locked || startReason)" class="system-status">{{ startReason || "此系统暂不支持启动" }}</small>
      </div>
    </div>
  </a-card>
</template>

<style scoped>
.system-card { position: relative; height: 100%; border-radius: 16px; }
.system-card :deep(.ant-card-body) { padding: 1.75rem 1.5rem 1.5rem; }
.system-card-body { display: grid; grid-template-columns: minmax(0, 1fr); justify-items: center; gap: 0.625rem; text-align: center; }
.system-edit-badge {
  position: absolute;
  top: 0.75rem;
  right: 0.75rem;
  display: grid;
  place-items: center;
  width: 2rem;
  height: 2rem;
  padding: 0;
  border: 1px solid #d9d9d9;
  border-radius: 999px;
  color: var(--muted);
  background: #fff;
  font-size: 0.9rem;
  cursor: pointer;
  transition: color 0.2s, border-color 0.2s, background 0.2s;
}
.system-edit-badge:not(:disabled):hover { color: var(--accent); border-color: var(--accent); background: #e6f4ff; }
.system-edit-badge:disabled { cursor: not-allowed; opacity: 0.5; }
.system-edit-badge:focus-visible { outline: 2px solid var(--accent); outline-offset: 2px; }
.system-icon {
  display: grid;
  place-items: center;
  width: 5rem;
  height: 5rem;
  border-radius: 20px;
  font-size: 2.5rem;
  color: var(--accent);
  background: #e6f4ff;
}
.system-icon-linux { background: #f5f5f5; background: color-mix(in srgb, currentColor 8%, white); }
.system-icon-other { color: #595959; background: #f5f5f5; }
.system-name {
  display: -webkit-box;
  height: 2lh;
  font-size: 1.15rem;
  overflow-wrap: anywhere;
  overflow: hidden;
  -webkit-box-orient: vertical;
  -webkit-line-clamp: 2;
}
.system-tags { max-width: 100%; justify-content: center; }
.system-tags :deep(.ant-space-item:last-child) { min-width: 0; }
.system-tags :deep(.ant-tag) { display: block; margin-inline-end: 0; overflow: hidden; text-overflow: ellipsis; }
.system-actions { display: grid; gap: 0.5rem; width: 100%; margin-top: 0.25rem; }
.system-start { min-height: 2.75rem; font-weight: 600; }
.system-status { color: var(--muted); font-size: 0.85rem; overflow-wrap: anywhere; }
.menu-reason { display: block; color: #595959; white-space: normal; overflow-wrap: anywhere; }
</style>

<style>
.system-menu { max-width: min(21rem, calc(100vw - 24px)); overflow-y: auto; overscroll-behavior: contain; }
.system-menu [data-system-menu-item="delete"]:not([aria-disabled="true"]),
.system-menu [data-system-menu-item="delete"]:not([aria-disabled="true"]) .ant-dropdown-menu-title-content { color: #cf1322; }
.system-menu [data-system-menu-item]:focus-visible { outline: 2px solid #1677ff; outline-offset: -2px; }
</style>
