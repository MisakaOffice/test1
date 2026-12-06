<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import { Alert as AAlert, Button as AButton, Card as ACard, Checkbox as ACheckbox, Space as ASpace, Tag as ATag, TypographyText as ATypographyText, TypographyTitle as ATypographyTitle } from "ant-design-vue";
import { ArrowDownOutlined, ArrowLeftOutlined, ArrowUpOutlined, ReloadOutlined, SendOutlined } from "@ant-design/icons-vue";
import { canDiscardLanStaging, canRegisterLanReference, formatLanAction, formatLanEstimate, formatLanMetrics, formatLanResume, formatLanRevision, isLanTransferAction } from "./lan-types";
import type { CloudOSLanRequests, CloudOSLanRole, CloudOSLanRuntimeApi, CloudOSLanSnapshot, CloudOSLanTopology, CloudOSLanVerb } from "./lan-types";
import { formatPortableSize } from "./portable-types";

const props = defineProps<{ runtime: CloudOSLanRuntimeApi; initialState?: CloudOSLanSnapshot; backLabel?: string }>();
const emit = defineEmits<{ close: [recheck: boolean] }>();
const snapshot = shallowRef(props.initialState);
const pending = ref<CloudOSLanVerb>();
const error = ref("");
const refreshError = ref("");
const role = ref<CloudOSLanRole | "">("");
const nic = ref("");
const manualIP = ref("");
const topology = ref<CloudOSLanTopology>("p2p");
const selected = ref<string[]>([]);
let timer: ReturnType<typeof setTimeout> | undefined;
let closed = false;

const phases: Record<string, string> = {
  idle: "未进入同传模式", ready: "就绪", waiting: "等待邀请或接收端确认", invited: "等待接收端确认", pending: "等待确认",
  preparing: "准备映像", prepare: "准备映像", sending: "正在发送", receiving: "正在接收或复用数据", transferring: "正在传输",
  verifying: "正在校验", installing: "正在安装", paused: "已暂停，可以续传", interrupted: "连接中断，等待续传",
  "waiting-resume": "等待续传", cancelled: "已取消", failed: "失败", rejected: "接收端已拒绝", done: "任务结束",
  "up-to-date": "已同步，无需传输", "receipt-pending": "等待安装回执", offline: "离线，尚未收到回执", registering: "正在校验并登记参考映像",
  indexing: "正在准备映像块索引", pairing: "发送会话进行中（见逐台状态）"
};
const phaseText = (phase: string) => Object.hasOwn(phases, phase) ? phases[phase] : phase || "等待状态";
const busyPhases = new Set(["preparing", "prepare", "sending", "receiving", "transferring", "verifying", "installing", "registering", "indexing", "pairing"]);
const resumePhases = new Set(["paused", "cancelled", "interrupted", "waiting-resume", "failed", "receipt-pending", "offline"]);
const inMode = computed(() => !!snapshot.value && snapshot.value.role !== "off");
const running = computed(() => busyPhases.has(snapshot.value?.phase ?? ""));
const receipt = computed(() => snapshot.value?.role === "receiver" && snapshot.value.phase === "done");
const resuming = computed(() => resumePhases.has(snapshot.value?.phase ?? ""));
const peerList = computed(() => snapshot.value?.peers ?? []);
const orderedPeers = computed(() => selected.value.flatMap((id) => peerList.value.find((peer) => peer.id === id) ?? []));
const plans = computed(() => orderedPeers.value.filter(({ action }) => isLanTransferAction(action)));
const counts = computed(() => ({ complete: peerList.value.filter(({ phase }) => phase === "done").length,
  failed: peerList.value.filter(({ phase }) => phase === "failed").length }));
const canEnter = computed(() => !!role.value && !!snapshot.value?.interfaces.some(({ name }) => name === nic.value));
const addresses = computed(() => {
  const interfaces = snapshot.value?.interfaces ?? [];
  const selected = interfaces.find(({ name }) => name === nic.value);
  return selected ? [selected] : interfaces;
});

function schedule(): void {
  clearTimeout(timer);
  if (!closed && (inMode.value || running.value)) timer = setTimeout(() => { void run("status", {}, true); }, 1500);
}

async function run<Verb extends CloudOSLanVerb>(verb: Verb, request: CloudOSLanRequests[Verb], background = false): Promise<void> {
  if (pending.value || closed) return;
  clearTimeout(timer);
  pending.value = verb;
  if (!background) error.value = "";
  try {
    const reply = await props.runtime.desktopLan(verb, request);
    if (closed) return;
    if (!reply.ok) throw new Error(reply.message);
    const next = reply.result;
    refreshError.value = "";
    snapshot.value = next;
    const visible = new Set(next.peers.map(({ id }) => id));
    selected.value = selected.value.filter((id) => visible.has(id));
    if (verb === "leave" && next.role === "off") finish();
  } catch (cause) {
    if (closed) return;
    const message = cause instanceof Error && cause.message ? cause.message : "未能确认同传操作结果。";
    if (background) refreshError.value = `状态未更新：${message}`;
    else error.value = message;
  } finally {
    pending.value = undefined;
    schedule();
  }
}

function enter(): void {
  if (role.value && canEnter.value) void run("enter", { role: role.value, interface: nic.value });
}

function setSelected(id: string, checked: boolean): void {
  selected.value = checked ? [...selected.value.filter((value) => value !== id), id] : selected.value.filter((value) => value !== id);
}

function movePeer(index: number, shift: number): void {
  const next = [...selected.value];
  const target = index + shift;
  if (index < 0 || target < 0 || target >= next.length) return;
  [next[index], next[target]] = [next[target], next[index]];
  selected.value = next;
}

function send(): void {
  if (plans.value.length > 0 && !running.value) void run("send", { peers: plans.value.map(({ id }) => id), topology: topology.value });
}

function finish(): void {
  closed = true;
  clearTimeout(timer);
  emit("close", true);
}

onMounted(() => {
  if (props.initialState) schedule();
  else void run("status", {});
});
onBeforeUnmount(() => {
  closed = true;
  clearTimeout(timer);
});
</script>

<template>
  <section class="lan-panel" aria-labelledby="lan-title">
    <a-typography-title id="lan-title" :level="4" class="lan-title">局域网同传</a-typography-title>
    <a-alert v-if="error" type="error" show-icon :message="error" />
    <a-typography-text v-if="refreshError" type="warning" role="status">{{ refreshError }}</a-typography-text>
    <a-typography-text v-if="snapshot?.message" type="secondary" role="status">{{ snapshot.message }}</a-typography-text>
    <template v-if="snapshot && !inMode">
      <a-card size="small" title="进入同传模式" class="lan-card">
        <a-space direction="vertical" :size="12" class="lan-stack">
          <a-typography-text type="secondary">选择角色和已连接的网卡。未进入同传模式时不监听网络；发现终端不会写盘。</a-typography-text>
          <div class="lan-row">
            <select class="lan-select" v-model="role" aria-label="同传角色" :disabled="!!pending || running">
              <option value="" disabled>选择角色</option>
              <option value="sender">发送端</option>
              <option value="receiver">接收端</option>
            </select>
            <select class="lan-select" v-model="nic" aria-label="同传网卡" :disabled="!!pending || running">
              <option value="" disabled>选择网卡</option>
              <option v-for="item in snapshot.interfaces" :key="item.name" :value="item.name">{{ item.name }} · {{ item.ip }}</option>
            </select>
            <a-button type="primary" data-action="lan-enter" :disabled="!!pending || running || !canEnter" @click="enter">
              <span>{{ role === "receiver" ? "等待接收" : role === "sender" ? "进入发送模式" : "进入同传模式" }}</span>
            </a-button>
            <a-button :disabled="!!pending || running" @click="run('interfaces', {})">
              <template #icon><ReloadOutlined /></template>
              刷新网卡
            </a-button>
          </div>
          <a-typography-text v-if="!snapshot.interfaces.length" type="secondary">没有可用的已连接 IPv4 网卡。</a-typography-text>
        </a-space>
      </a-card>
    </template>

    <template v-if="snapshot && (inMode || running)">
      <a-card size="small" title="本机状态" class="lan-card">
        <a-space direction="vertical" :size="8" class="lan-stack">
          <p class="lan-status" role="status">
            <a-tag :color="snapshot.role === 'sender' ? 'blue' : snapshot.role === 'receiver' ? 'green' : 'default'">{{ snapshot.role === "sender" ? "发送端" : snapshot.role === "receiver" ? "接收端" : "本机" }}</a-tag>
            · {{ snapshot.role === "receiver" && snapshot.phase === "ready" ? "等待发送端发现及发出邀请" : phaseText(snapshot.phase) }} · 本机 {{ formatLanRevision(snapshot.revision) }}
          </p>
          <a-typography-text v-if="addresses.length" type="secondary">本机网卡：{{ addresses.map(({ name, ip }) => `${name} (${ip})`).join('、') }}</a-typography-text>
          <a-typography-text v-if="snapshot.fingerprint" type="secondary" class="lan-fingerprint">本机指纹：<a-typography-text code>{{ snapshot.fingerprint }}</a-typography-text></a-typography-text>
          <a-typography-text v-if="formatLanMetrics(snapshot)" type="secondary">{{ formatLanMetrics(snapshot) }}</a-typography-text>
          <a-typography-text v-if="snapshot.role === 'receiver' && snapshot.resumedBytes" type="secondary">{{ formatLanResume(snapshot.resumedBytes) }}</a-typography-text>
          <a-typography-text v-if="receipt" type="success" strong role="status">
            已安装 {{ snapshot.revision > 0 ? formatLanRevision(snapshot.revision) : "V0" }}，可拔网线启动。不会自动重启。
          </a-typography-text>
          <div v-if="snapshot.totalBytes > 0" class="lan-progress">
            <progress aria-label="同传总体进度" :value="snapshot.completedBytes" :max="snapshot.totalBytes" />
            <span>{{ formatPortableSize(snapshot.completedBytes) }} / {{ formatPortableSize(snapshot.totalBytes) }}；剩余 {{ formatPortableSize(Math.max(0, snapshot.totalBytes - snapshot.completedBytes)) }}</span>
          </div>
        </a-space>
      </a-card>
    </template>

    <template v-if="snapshot?.role === 'sender'">
      <a-card size="small" title="接收端" class="lan-card">
        <a-space direction="vertical" :size="12" class="lan-stack">
          <form class="lan-row" @submit.prevent="run('lookup', { ip: manualIP.trim() })">
            <a-button data-action="lan-discover" :disabled="!!pending || running" @click="run('discover', {})">发现终端</a-button>
            <input class="lan-input" v-model="manualIP" aria-label="接收端 IPv4 地址" placeholder="接收端 IPv4 地址" maxlength="15" :disabled="!!pending || running" />
            <a-button html-type="submit" :disabled="!!pending || running || !manualIP.trim()">添加 IP</a-button>
          </form>
          <a-typography-text v-if="!peerList.length" type="secondary">尚无接收端。请让目标设备进入接收模式，再发现或添加其 IP。</a-typography-text>
          <template v-else>
            <a-typography-text type="secondary">已收到回执 {{ counts.complete }} 台，失败 {{ counts.failed }} 台。传输结束不等于安装完成。</a-typography-text>
            <ul class="lan-list" aria-label="接收端预览">
              <li v-for="peer in peerList" :key="peer.id" class="lan-device">
                <a-checkbox :checked="selected.includes(peer.id)" :disabled="!!pending || running || !isLanTransferAction(peer.action)"
                  @change="setSelected(peer.id, $event.target.checked)">
                  <strong>{{ peer.name || peer.id }}</strong> · {{ peer.ip }}
                </a-checkbox>
                <p v-if="peer.phase === 'done'" class="lan-complete">已收到 {{ peer.revision > 0 ? formatLanRevision(peer.revision) : "V0" }} 的安装回执</p>
                <p v-else>{{ formatLanRevision(peer.revision) }} → {{ snapshot.revision > 0 ? formatLanRevision(snapshot.revision) : "V0／未登记 V1" }} · {{ formatLanAction(peer.action) }}<template v-if="peer.behind"> · 落后 {{ peer.behind }} 个修订</template></p>
                <p class="hint">{{ formatLanEstimate(peer.action, peer.totalBytes) }} · {{ phaseText(peer.phase) }}<template v-if="peer.message"> · {{ peer.message }}</template></p>
                <p v-if="peer.freeBytes !== undefined" class="hint">可用空间 {{ formatPortableSize(peer.freeBytes) }}</p>
                <p v-if="formatLanMetrics(peer)" class="hint">{{ formatLanMetrics(peer) }}</p>
                <p v-if="peer.resumedBytes" class="hint">{{ formatLanResume(peer.resumedBytes) }}</p>
                <p v-if="peer.fingerprint" class="lan-fingerprint hint">终端指纹：<code>{{ peer.fingerprint }}</code></p>
                <div v-if="peer.totalBytes > 0" class="lan-progress">
                  <progress :aria-label="`${peer.name || peer.ip} 同传进度`" :value="peer.completedBytes" :max="peer.totalBytes" />
                  <span>{{ formatPortableSize(peer.completedBytes) }} / {{ formatPortableSize(peer.totalBytes) }}</span>
                </div>
              </li>
            </ul>
            <div class="lan-row">
              <select class="lan-select" v-model="topology" aria-label="同传拓扑" :disabled="!!pending || running">
                <option value="p2p">P2P（默认）</option><option value="chain">手拉手</option>
              </select>
              <a-button type="primary" data-action="lan-send" :disabled="!!pending || running || !plans.length" @click="send">
                <template #icon><SendOutlined /></template>
                {{ resuming ? "确认续传" : "确认发送邀请" }}
              </a-button>
            </div>
            <template v-if="topology === 'chain' && plans.length">
              <a-typography-text type="secondary">{{ ['发送端', ...plans.map(({ name, ip }) => name || ip)].join(' → ') }}</a-typography-text>
              <ol class="lan-list" aria-label="手拉手顺序">
                <li v-for="(peer, index) in orderedPeers" :key="peer.id" class="lan-row lan-order">
                  <a-tag color="blue">{{ index + 1 }}</a-tag>
                  <span class="lan-order-name">{{ peer.name || peer.ip }}</span>
                  <a-button size="small" :aria-label="`上移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === 0" @click="movePeer(index, -1)">
                    <template #icon><ArrowUpOutlined /></template>
                    <span>上移</span>
                  </a-button>
                  <a-button size="small" :aria-label="`下移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === orderedPeers.length - 1" @click="movePeer(index, 1)">
                    <template #icon><ArrowDownOutlined /></template>
                    <span>下移</span>
                  </a-button>
                </li>
              </ol>
            </template>
          </template>
        </a-space>
      </a-card>
    </template>

    <template v-if="snapshot?.role === 'receiver' && (!receipt || snapshot.offers.length)">
      <a-card size="small" title="接收邀请" class="lan-card">
        <a-space direction="vertical" :size="12" class="lan-stack">
          <a-typography-text v-if="!snapshot.offers.length && !running" type="secondary">{{ resuming ? "请让发送端重新发送邀请，接受后可继续使用保留的断点。" : "等待发送端发出邀请。请勿接受来源不明的映像。" }}</a-typography-text>
          <ul v-if="snapshot.offers.length" class="lan-list" aria-label="接收邀请">
            <li v-for="offer in snapshot.offers" :key="offer.id" class="lan-device">
              <strong>{{ offer.sender }} · {{ offer.ip }}</strong>
              <p>{{ formatLanRevision(snapshot.revision) }} → {{ offer.revision > 0 ? formatLanRevision(offer.revision) : "V0" }} · {{ formatLanAction(offer.action) }}<template v-if="offer.behind"> · 落后 {{ offer.behind }} 个修订</template></p>
              <p class="hint">{{ formatLanEstimate(offer.action, offer.totalBytes) }}。确认后才允许传输及安装，不会自动重启。</p>
              <p v-if="offer.fingerprint" class="lan-fingerprint hint">来源指纹：<code>{{ offer.fingerprint }}</code>。请与发送设备的本机指纹核对。</p>
              <p v-else class="hint">尚未提供来源指纹，不能接受此邀请。</p>
              <div class="lan-row">
                <a-button type="primary" data-action="lan-accept" :disabled="!!pending || running || !offer.fingerprint || !isLanTransferAction(offer.action)" @click="run('accept', { offerId: offer.id })">{{ resuming ? "核对指纹并续传" : "核对指纹并接受" }}</a-button>
                <a-button danger :disabled="!!pending || running" @click="run('reject', { offerId: offer.id })">拒绝邀请</a-button>
              </div>
            </li>
          </ul>
        </a-space>
      </a-card>
    </template>

    <div class="lan-row">
      <a-button v-if="snapshot && canRegisterLanReference(snapshot)" data-action="lan-reference" :disabled="!!pending || running" @click="run('reference', {})">登记参考映像 V1 r1</a-button>
      <a-button :disabled="!!pending" @click="run('status', {})">
        <template #icon><ReloadOutlined /></template>
        刷新状态
      </a-button>
      <a-button v-if="inMode && running" data-action="lan-cancel" :disabled="!!pending" @click="run('cancel', {})">暂停任务／保留断点</a-button>
      <a-button v-if="snapshot && canDiscardLanStaging(snapshot)" danger data-action="lan-discard" :disabled="!!pending" @click="run('discard', {})">清除接收暂存</a-button>
      <a-button v-if="inMode" data-action="lan-leave" :disabled="!!pending" @click="run('leave', {})">退出同传</a-button>
      <a-button v-else data-action="lan-back" :disabled="!!pending || running" @click="finish">
        <template #icon><ArrowLeftOutlined /></template>
        {{ backLabel ?? '返回映像管理' }}
      </a-button>
    </div>
    <a-typography-text v-if="pending && pending !== 'status'" type="secondary" role="status">正在等待本机同传运行时确认…</a-typography-text>
    <a-typography-text v-if="inMode" type="secondary">发送、接收、登记和清除操作需要本机确认。同传邀请仍须由接收端核对指纹并接受。</a-typography-text>
  </section>
</template>

<style scoped>
.lan-panel, .lan-device { display: grid; gap: 0.65rem; min-width: 0; }
.lan-panel { padding: 16px; border-radius: 8px; background: #f5f7fa; }
.lan-title { margin: 0 !important; }
.lan-card { width: 100%; background: #fff; border-radius: 8px; }
.lan-stack { display: flex; width: 100%; }
p { margin: 0; }
.lan-row { display: flex; flex-wrap: wrap; align-items: center; gap: 0.4rem; }
.lan-status { display: flex; flex-wrap: wrap; align-items: center; gap: 4px; }
.lan-select, .lan-input {
  box-sizing: border-box; min-width: 10rem; min-height: 32px; padding: 4px 11px;
  border: 1px solid #d9d9d9; border-radius: 6px; background: #fff; color: rgba(0, 0, 0, 0.88);
  font: inherit; line-height: 1.5715; transition: border-color 0.2s, box-shadow 0.2s;
}
.lan-select:hover, .lan-input:hover { border-color: #4096ff; }
.lan-select:focus-visible, .lan-input:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.lan-select:disabled, .lan-input:disabled { color: rgba(0, 0, 0, 0.25); background: rgba(0, 0, 0, 0.04); cursor: not-allowed; }
.lan-list { display: grid; gap: 0.5rem; padding: 0; margin: 0; list-style: none; max-height: 18rem; overflow: auto; }
.lan-device { padding: 0.65rem 0.75rem; background: #fafafa; border: 1px solid #f0f0f0; border-radius: 8px; }
.lan-order { padding: 0.35rem 0.5rem; background: #fafafa; border-radius: 6px; }
.lan-order-name { flex: 1; min-width: 0; }
.lan-progress { display: grid; gap: 0.2rem; font-size: 0.9rem; }
.lan-progress progress { width: 100%; height: 8px; accent-color: #1677ff; }
.lan-fingerprint { overflow-wrap: anywhere; }
.lan-complete { color: #389e0d; font-weight: 600; }
.hint { color: rgba(0, 0, 0, 0.45); }
</style>
