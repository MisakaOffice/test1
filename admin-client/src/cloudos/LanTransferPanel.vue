<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import { canDiscardLanStaging, canRegisterLanReference, formatLanAction, formatLanEstimate, formatLanMetrics, formatLanResume, formatLanRevision, isLanTransferAction } from "./lan-types";
import type { CloudOSLanRequests, CloudOSLanRole, CloudOSLanRuntimeApi, CloudOSLanSnapshot, CloudOSLanTopology, CloudOSLanVerb } from "./lan-types";
import { formatPortableSize } from "./portable-types";

const props = defineProps<{ runtime: CloudOSLanRuntimeApi; initialState?: CloudOSLanSnapshot }>();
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
    <h2 id="lan-title">局域网同传</h2>
    <p v-if="error" class="error" role="alert">{{ error }}</p>
    <p v-if="refreshError" class="error" role="status">{{ refreshError }}</p>
    <p v-if="snapshot?.message" class="hint" role="status">{{ snapshot.message }}</p>
    <template v-if="snapshot && !inMode">
      <p class="hint">选择角色和已连接的网卡。未进入同传模式时不监听网络；发现终端不会写盘。</p>
      <div class="lan-row">
        <select v-model="role" aria-label="同传角色" :disabled="!!pending || running">
          <option value="" disabled>选择角色</option>
          <option value="sender">发送端</option>
          <option value="receiver">接收端</option>
        </select>
        <select v-model="nic" aria-label="同传网卡" :disabled="!!pending || running">
          <option value="" disabled>选择网卡</option>
          <option v-for="item in snapshot.interfaces" :key="item.name" :value="item.name">{{ item.name }} · {{ item.ip }}</option>
        </select>
        <button type="button" data-action="lan-enter" :disabled="!!pending || running || !canEnter" @click="enter">
          {{ role === "receiver" ? "等待接收" : role === "sender" ? "进入发送模式" : "进入同传模式" }}
        </button>
        <button type="button" :disabled="!!pending || running" @click="run('interfaces', {})">刷新网卡</button>
      </div>
      <p v-if="!snapshot.interfaces.length" class="hint">没有可用的已连接 IPv4 网卡。</p>
    </template>

    <template v-if="snapshot && (inMode || running)">
      <p role="status">{{ snapshot.role === "sender" ? "发送端" : snapshot.role === "receiver" ? "接收端" : "本机" }} · {{ snapshot.role === "receiver" && snapshot.phase === "ready" ? "等待发送端发现及发出邀请" : phaseText(snapshot.phase) }} · 本机 {{ formatLanRevision(snapshot.revision) }}</p>
      <p v-if="addresses.length" class="hint">本机网卡：{{ addresses.map(({ name, ip }) => `${name} (${ip})`).join('、') }}</p>
      <p v-if="snapshot.fingerprint" class="lan-fingerprint hint">本机指纹：<code>{{ snapshot.fingerprint }}</code></p>
      <p v-if="formatLanMetrics(snapshot)" class="hint">{{ formatLanMetrics(snapshot) }}</p>
      <p v-if="snapshot.role === 'receiver' && snapshot.resumedBytes" class="hint">{{ formatLanResume(snapshot.resumedBytes) }}</p>
      <p v-if="receipt" class="lan-complete" role="status">
        已安装 {{ snapshot.revision > 0 ? formatLanRevision(snapshot.revision) : "V0" }}，可拔网线启动。不会自动重启。
      </p>
      <div v-if="snapshot.totalBytes > 0" class="lan-progress">
        <progress aria-label="同传总体进度" :value="snapshot.completedBytes" :max="snapshot.totalBytes" />
        <span>{{ formatPortableSize(snapshot.completedBytes) }} / {{ formatPortableSize(snapshot.totalBytes) }}；剩余 {{ formatPortableSize(Math.max(0, snapshot.totalBytes - snapshot.completedBytes)) }}</span>
      </div>
    </template>

    <template v-if="snapshot?.role === 'sender'">
      <form class="lan-row" @submit.prevent="run('lookup', { ip: manualIP.trim() })">
        <button type="button" data-action="lan-discover" :disabled="!!pending || running" @click="run('discover', {})">发现终端</button>
        <input v-model="manualIP" aria-label="接收端 IPv4 地址" placeholder="接收端 IPv4 地址" maxlength="15" :disabled="!!pending || running" />
        <button type="submit" :disabled="!!pending || running || !manualIP.trim()">添加 IP</button>
      </form>
      <p v-if="!peerList.length" class="hint">尚无接收端。请让目标设备进入接收模式，再发现或添加其 IP。</p>
      <template v-else>
        <p class="hint">已收到回执 {{ counts.complete }} 台，失败 {{ counts.failed }} 台。传输结束不等于安装完成。</p>
        <ul class="lan-list" aria-label="接收端预览">
          <li v-for="peer in peerList" :key="peer.id" class="lan-device">
            <label>
              <input type="checkbox" :checked="selected.includes(peer.id)" :disabled="!!pending || running || !isLanTransferAction(peer.action)"
                @change="setSelected(peer.id, ($event.target as HTMLInputElement).checked)" />
              {{ peer.name || peer.id }} · {{ peer.ip }}
            </label>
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
          <select v-model="topology" aria-label="同传拓扑" :disabled="!!pending || running">
            <option value="p2p">P2P（默认）</option><option value="chain">手拉手</option>
          </select>
          <button type="button" data-action="lan-send" :disabled="!!pending || running || !plans.length" @click="send">{{ resuming ? "确认续传" : "确认发送邀请" }}</button>
        </div>
        <template v-if="topology === 'chain' && plans.length">
          <p class="hint">{{ ['发送端', ...plans.map(({ name, ip }) => name || ip)].join(' → ') }}</p>
          <ol class="lan-list" aria-label="手拉手顺序">
            <li v-for="(peer, index) in orderedPeers" :key="peer.id" class="lan-row">
              <span>{{ peer.name || peer.ip }}</span>
              <button type="button" :aria-label="`上移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === 0" @click="movePeer(index, -1)">上移</button>
              <button type="button" :aria-label="`下移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === orderedPeers.length - 1" @click="movePeer(index, 1)">下移</button>
            </li>
          </ol>
        </template>
      </template>
    </template>

    <template v-if="snapshot?.role === 'receiver' && (!receipt || snapshot.offers.length)">
      <p v-if="!snapshot.offers.length && !running" class="hint">{{ resuming ? "请让发送端重新发送邀请，接受后可继续使用保留的断点。" : "等待发送端发出邀请。请勿接受来源不明的映像。" }}</p>
      <ul v-if="snapshot.offers.length" class="lan-list" aria-label="接收邀请">
        <li v-for="offer in snapshot.offers" :key="offer.id" class="lan-device">
          <strong>{{ offer.sender }} · {{ offer.ip }}</strong>
          <p>{{ formatLanRevision(snapshot.revision) }} → {{ offer.revision > 0 ? formatLanRevision(offer.revision) : "V0" }} · {{ formatLanAction(offer.action) }}<template v-if="offer.behind"> · 落后 {{ offer.behind }} 个修订</template></p>
          <p class="hint">{{ formatLanEstimate(offer.action, offer.totalBytes) }}。确认后才允许传输及安装，不会自动重启。</p>
          <p v-if="offer.fingerprint" class="lan-fingerprint hint">来源指纹：<code>{{ offer.fingerprint }}</code>。请与发送设备的本机指纹核对。</p>
          <p v-else class="hint">尚未提供来源指纹，不能接受此邀请。</p>
          <div class="lan-row">
            <button type="button" data-action="lan-accept" :disabled="!!pending || running || !offer.fingerprint || !isLanTransferAction(offer.action)" @click="run('accept', { offerId: offer.id })">{{ resuming ? "核对指纹并续传" : "核对指纹并接受" }}</button>
            <button type="button" :disabled="!!pending || running" @click="run('reject', { offerId: offer.id })">拒绝邀请</button>
          </div>
        </li>
      </ul>
    </template>

    <div class="lan-row">
      <button v-if="snapshot && canRegisterLanReference(snapshot)" type="button" data-action="lan-reference" :disabled="!!pending || running" @click="run('reference', {})">登记参考映像 V1 r1</button>
      <button type="button" :disabled="!!pending" @click="run('status', {})">刷新状态</button>
      <button v-if="inMode && running" type="button" data-action="lan-cancel" :disabled="!!pending" @click="run('cancel', {})">暂停任务／保留断点</button>
      <button v-if="snapshot && canDiscardLanStaging(snapshot)" type="button" data-action="lan-discard" :disabled="!!pending" @click="run('discard', {})">清除接收暂存</button>
      <button v-if="inMode" type="button" data-action="lan-leave" :disabled="!!pending" @click="run('leave', {})">退出同传</button>
      <button v-else type="button" data-action="lan-back" :disabled="!!pending || running" @click="finish">返回映像管理</button>
    </div>
    <p v-if="pending && pending !== 'status'" class="hint" role="status">正在等待本机同传运行时确认…</p>
    <p v-if="inMode" class="hint">发送、接收、登记和清除操作需要本机确认。同传邀请仍须由接收端核对指纹并接受。</p>
  </section>
</template>

<style scoped>
.lan-panel, .lan-device { display: grid; gap: 0.65rem; min-width: 0; }
.lan-panel { padding-top: 0.75rem; border-top: 1px solid var(--line); }
h2, p { margin: 0; }
h2 { font-size: 1.15rem; }
.lan-row { display: flex; flex-wrap: wrap; align-items: center; gap: 0.4rem; }
button, select, input:not([type="checkbox"]) { padding: 0.4rem 0.55rem; border-radius: 0.45rem; border: 1px solid var(--line); background: #fff; color: inherit; font: inherit; }
button:disabled, select:disabled, input:disabled { opacity: 0.55; }
button:not(:disabled) { cursor: pointer; }
.lan-list { display: grid; gap: 0.5rem; padding: 0; margin: 0; list-style: none; max-height: 18rem; overflow: auto; }
.lan-device { padding: 0.65rem; background: #f2f6f9; border-radius: 0.55rem; }
.lan-progress { display: grid; gap: 0.2rem; font-size: 0.9rem; }
.lan-progress progress { width: 100%; accent-color: var(--accent); }
.lan-fingerprint { overflow-wrap: anywhere; }
.lan-complete { color: #176047; font-weight: 650; }
.hint { color: var(--muted); }
.error { color: #9c2626; }
</style>
