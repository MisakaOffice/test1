<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, shallowRef } from "vue";
import {
  Alert as AAlert, Button as AButton, Checkbox as ACheckbox, Input as AInput, Progress as AProgress,
  RadioButton as ARadioButton, RadioGroup as ARadioGroup, Select as ASelect, Spin as ASpin, Tag as ATag
} from "ant-design-vue";
import { ArrowDownOutlined, ArrowUpOutlined, CloudDownloadOutlined, CloudUploadOutlined, ReloadOutlined, SearchOutlined, SendOutlined } from "@ant-design/icons-vue";
import { canDiscardLanStaging, canRegisterLanReference, isLanTransferAction } from "../../contracts/lan-types";
import { formatLanAction, formatLanEstimate, formatLanRevision, formatPortableSize } from "../../adapters/confirmation-text";
import { formatLanMetrics, formatLanResume } from "../../adapters/lan-display";
import type { CloudOSLanRequests, CloudOSLanRole, CloudOSLanRuntimeApi, CloudOSLanSnapshot, CloudOSLanTopology, CloudOSLanVerb } from "../../contracts/lan-types";
import IconChoices from "../../shared/IconChoices.vue";

const props = defineProps<{ runtime: CloudOSLanRuntimeApi; initialState?: CloudOSLanSnapshot; backLabel?: string; linuxInstance?: string; windowsFirstInstall?: boolean; receiveBlocked?: boolean }>();
const emit = defineEmits<{ close: [recheck: boolean] }>();
const received = shallowRef(props.initialState);
const adding = computed(() => props.linuxInstance === "new" || props.windowsFirstInstall);
const target = ref(props.initialState?.windowsFirstInstall || (props.windowsFirstInstall && !props.linuxInstance) ? "windows" : "linux");
const firstInstall = computed(() => target.value === "windows" && props.windowsFirstInstall);
const linuxTarget = computed(() => firstInstall.value ? undefined : props.linuxInstance);
const foreignSession = computed(() => {
  const state = received.value;
  return !!state && (state.role !== "off" || state.phase === "registering") &&
    ((state.linuxInstance || undefined) !== linuxTarget.value || !!state.windowsFirstInstall !== firstInstall.value || (adding.value && state.role !== "receiver"));
});
const snapshot = computed(() => foreignSession.value ? undefined : received.value);
const pending = ref<CloudOSLanVerb>();
const error = ref("");
const refreshError = ref("");
const role = ref<CloudOSLanRole | "">(adding.value ? "receiver" : "");
const roleChoices = [
  { value: "sender" as const, title: "发送端", description: "将本机映像发送到其他电脑", icon: CloudUploadOutlined },
  { value: "receiver" as const, title: "接收端", description: "接收并安装其他电脑的映像", icon: CloudDownloadOutlined }
];
const nic = ref<string>();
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
  inspecting: "正在核验本机映像", "inspection-failed": "映像核验失败", indexing: "正在准备映像块索引", pairing: "发送会话进行中（见逐台状态）"
};
const phaseText = (phase: string) => Object.hasOwn(phases, phase) ? phases[phase] : phase || "等待状态";
const busyPhases = new Set(["preparing", "prepare", "sending", "receiving", "transferring", "verifying", "installing", "registering", "indexing", "pairing"]);
const resumePhases = new Set(["paused", "cancelled", "interrupted", "waiting-resume", "failed", "receipt-pending", "offline"]);
const inMode = computed(() => !!snapshot.value && snapshot.value.role !== "off");
const inspecting = computed(() => snapshot.value?.phase === "inspecting");
const inspectionFailed = computed(() => snapshot.value?.phase === "inspection-failed");
const inspectionPending = computed(() => inspecting.value || inspectionFailed.value);
const running = computed(() => inspecting.value || busyPhases.has(snapshot.value?.phase ?? ""));
const receipt = computed(() => snapshot.value?.role === "receiver" && snapshot.value.phase === "done");
const resuming = computed(() => resumePhases.has(snapshot.value?.phase ?? ""));
const peerList = computed(() => snapshot.value?.peers ?? []);
const orderedPeers = computed(() => selected.value.flatMap((id) => peerList.value.find((peer) => peer.id === id) ?? []));
const plans = computed(() => orderedPeers.value.filter(({ action }) => isLanTransferAction(action)));
const counts = computed(() => ({ complete: peerList.value.filter(({ phase }) => phase === "done").length,
  failed: peerList.value.filter(({ phase }) => phase === "failed").length }));
const setupVisible = computed(() => !!snapshot.value && !inMode.value && !running.value);
const canEnter = computed(() => !(props.receiveBlocked && role.value === "receiver") && (!adding.value || firstInstall.value || linuxTarget.value === "new") && !!role.value && !!snapshot.value?.interfaces.some(({ name }) => name === nic.value));
const interfaces = computed(() => snapshot.value?.interfaces.map(item => ({ value: item.name, label: `${item.name} · ${item.ip}` })) ?? []);
const phaseLabel = computed(() => {
  const state = snapshot.value;
  if (!state) return "";
  if (state.role === "receiver" && state.phase === "ready") return "等待发送端邀请";
  if (state.role === "sender" && state.phase === "ready") return plans.value.length ? "已选择接收端" : "等待选择接收端";
  return phaseText(state.phase);
});
function percent(done: number, total: number): number {
  return total > 0 ? Math.min(100, Math.floor(done / total * 100)) : 0;
}
const overallPercent = computed(() => snapshot.value ? percent(snapshot.value.completedBytes, snapshot.value.totalBytes) : 0);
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
  if (pending.value || closed || foreignSession.value || (verb === "accept" && props.receiveBlocked)) return;
  clearTimeout(timer);
  pending.value = verb;
  if (!background) error.value = "";
  try {
    const reply = await props.runtime.desktopLan(verb, request);
    if (closed) return;
    if (!reply.ok) throw new Error(reply.message);
    const next = reply.result;
    refreshError.value = "";
    received.value = next;
    if (foreignSession.value) { selected.value = []; return; }
    if (next.role === "off" && !next.interfaces.some(item => item.name === nic.value)) nic.value = undefined;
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
  if (!role.value || !nic.value || !canEnter.value) return;
  const destination = firstInstall.value ? { windowsFirstInstall: true as const } : linuxTarget.value ? { linuxInstance: linuxTarget.value } : {};
  void run("enter", { role: role.value, interface: nic.value, ...destination });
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
  <section class="lan-panel" aria-label="局域网同传">
    <div class="lan-body">
      <h3 v-if="!backLabel">局域网同传</h3>
      <a-alert v-if="foreignSession" type="warning" show-icon message="其他系统正在同传。请返回系统选单，进入对应系统的网络同传。" />
      <a-alert v-if="receiveBlocked && (role === 'receiver' || snapshot?.role === 'receiver')" type="warning" show-icon message="请先切回还原模式，再接收系统映像。" />
      <a-alert v-if="error" type="error" show-icon :message="error" />
      <a-alert v-if="refreshError" type="warning" show-icon :message="refreshError" />
      <p v-if="!received && pending === 'status'" class="hint" role="status"><a-spin size="small" /> 正在读取本机网络状态…</p>
      <a-alert v-if="inspectionFailed" type="error" show-icon message="请检查本机映像，退出同传后重试。" :description="snapshot?.message" />
      <p v-else-if="snapshot?.message" class="hint" role="status">{{ snapshot.message }}</p>
      <template v-if="setupVisible">
        <template v-if="adding">
          <a-radio-group v-if="windowsFirstInstall && linuxInstance === 'new'" v-model:value="target" aria-label="接收系统类型" :disabled="!!pending">
            <a-radio-button value="linux">新 Linux 系统</a-radio-button>
            <a-radio-button value="windows">Windows 首装</a-radio-button>
          </a-radio-group>
          <a-alert type="info" show-icon :message="firstInstall ? 'Windows 首装：仅安装到已配置的空白系统分区，不覆盖已有系统。' : '本机作为接收端，接收为新系统，不覆盖已有系统。'" />
        </template>
        <div v-else class="lan-field">
          <h3>本机角色</h3>
          <IconChoices v-model="role" label="同传角色" :choices="roleChoices" :disabled="!!pending" />
        </div>
        <div class="lan-field">
          <h3>本机网卡</h3>
          <div class="lan-row">
            <a-select v-model:value="nic" class="lan-nic" aria-label="同传网卡" placeholder="选择与其他电脑在同一局域网的网卡"
              :options="interfaces" :disabled="!!pending || !interfaces.length" />
            <a-button data-action="lan-refresh-interfaces" :disabled="!!pending" :loading="pending === 'interfaces'" @click="run('interfaces', {})">
              <template #icon><ReloadOutlined /></template>刷新网卡
            </a-button>
          </div>
          <a-alert v-if="!interfaces.length" type="warning" show-icon message="没有可用的 IPv4 网卡。请检查网线和网络设置，再刷新网卡。" />
        </div>
        <p class="hint">{{ role === 'receiver' ? '收到邀请后，请核对发送端指纹。确认前不会安装映像。' : role === 'sender' ? '进入后可发现并选择接收端，发送邀请前不会传输映像。' : '请选择本机角色和网卡。进入同传模式前不会监听网络。' }}</p>
      </template>

      <section v-if="snapshot && (inMode || running)" class="lan-summary">
        <div class="lan-row" role="status">
          <a-tag :color="snapshot.role === 'receiver' ? 'green' : 'blue'" :bordered="false">{{ snapshot.role === 'sender' ? '发送端' : snapshot.role === 'receiver' ? '接收端' : '本机' }}</a-tag>
          <a-spin v-if="inspecting" size="small" />
          <strong>{{ phaseLabel }}</strong>
          <span v-if="!inspectionPending" class="lan-push">{{ adding && !receipt ? (firstInstall ? 'Windows 首装' : '接收为新系统') : `本机 · ${snapshot.revision || !receipt ? formatLanRevision(snapshot.revision) : 'V0'}` }}</span>
        </div>
        <p v-if="addresses.length" class="hint">本机网卡：{{ addresses.map(({ name, ip }) => `${name} (${ip})`).join('、') }}</p>
        <p v-if="snapshot.fingerprint" class="lan-fingerprint">本机指纹：<code>{{ snapshot.fingerprint }}</code></p>
        <div v-if="snapshot.totalBytes > 0" class="lan-progress">
          <div class="lan-row"><strong>传输进度 {{ overallPercent }}%</strong><span class="lan-push">{{ formatPortableSize(snapshot.completedBytes) }} / {{ formatPortableSize(snapshot.totalBytes) }}</span></div>
          <a-progress aria-label="同传总体进度" :aria-valuenow="overallPercent" :percent="overallPercent" :show-info="false"
            :status="snapshot.phase === 'failed' ? 'exception' : receipt ? 'success' : 'normal'" />
          <p class="hint">剩余 {{ formatPortableSize(Math.max(0, snapshot.totalBytes - snapshot.completedBytes)) }}<template v-if="formatLanMetrics(snapshot)"> · {{ formatLanMetrics(snapshot) }}</template></p>
        </div>
        <p v-else-if="formatLanMetrics(snapshot)" class="hint">{{ formatLanMetrics(snapshot) }}</p>
        <p v-if="snapshot.role === 'receiver' && snapshot.resumedBytes" class="hint">{{ formatLanResume(snapshot.resumedBytes) }}</p>
        <a-alert v-if="receipt" type="success" show-icon :message="`已安装 ${snapshot.revision > 0 ? formatLanRevision(snapshot.revision) : 'V0'}，可拔网线启动。不会自动重启。`"
          :description="adding ? '退出同传后可在系统选单查看新系统。' : undefined" />
      </section>
      <p v-if="linuxInstance && linuxInstance !== 'new' && setupVisible" class="hint">仅同传已发布的还原点，不包含个人数据盘。</p>

      <template v-if="snapshot?.role === 'sender' && !inspectionPending">
        <section class="lan-field">
          <div class="lan-row">
            <h3>接收端（{{ peerList.length }} 台）</h3>
            <span v-if="peerList.length" class="hint lan-push">已收到回执 {{ counts.complete }} 台，失败 {{ counts.failed }} 台</span>
          </div>
          <form class="lan-row" @submit.prevent="manualIP.trim() && !running && run('lookup', { ip: manualIP.trim() })">
            <a-button data-action="lan-discover" :loading="pending === 'discover'" :disabled="!!pending || running" @click="run('discover', {})">
              <template #icon><SearchOutlined /></template>发现终端
            </a-button>
            <a-input v-model:value="manualIP" class="lan-ip" aria-label="接收端 IPv4 地址" placeholder="接收端 IPv4 地址" :maxlength="15" :disabled="!!pending || running" />
            <a-button html-type="submit" :loading="pending === 'lookup'" :disabled="!!pending || running || !manualIP.trim()">添加 IP</a-button>
          </form>
          <p v-if="!peerList.length" class="lan-waiting">请先让其他电脑进入接收模式，再点击「发现终端」或手动添加 IP。</p>
          <ul v-else class="lan-list" aria-label="接收端预览">
            <li v-for="peer in peerList" :key="peer.id" class="lan-device" :class="{ selected: selected.includes(peer.id) }">
              <div class="lan-row">
                <a-checkbox :checked="selected.includes(peer.id)" :disabled="!!pending || running || !isLanTransferAction(peer.action)"
                  @change="setSelected(peer.id, $event.target.checked)">
                  <strong>{{ peer.name || peer.id }}</strong> · {{ peer.ip }}
                </a-checkbox>
                <a-tag class="lan-push" :color="peer.phase === 'done' ? 'success' : peer.phase === 'failed' ? 'error' : 'blue'">{{ peer.phase === 'done' ? '已安装' : phaseText(peer.phase) }}</a-tag>
              </div>
              <p v-if="peer.phase === 'done'" class="lan-complete">已收到 {{ peer.revision > 0 ? formatLanRevision(peer.revision) : 'V0' }} 的安装回执</p>
              <p v-else>{{ formatLanRevision(peer.revision) }} → {{ snapshot.revision > 0 ? formatLanRevision(snapshot.revision) : 'V0／未登记 V1' }} · {{ formatLanAction(peer.action) }}<template v-if="peer.behind"> · 落后 {{ peer.behind }} 个修订</template></p>
              <p v-if="peer.phase !== 'done'" class="hint">{{ formatLanEstimate(peer.action, peer.totalBytes) }}<template v-if="peer.freeBytes !== undefined"> · 可用空间 {{ formatPortableSize(peer.freeBytes) }}</template></p>
              <p v-if="peer.message" class="hint">{{ peer.message }}</p>
              <p v-if="formatLanMetrics(peer)" class="hint">{{ formatLanMetrics(peer) }}</p>
              <p v-if="peer.resumedBytes" class="hint">{{ formatLanResume(peer.resumedBytes) }}</p>
              <details v-if="peer.fingerprint" class="lan-fingerprint"><summary>终端指纹</summary><code>{{ peer.fingerprint }}</code></details>
              <div v-if="peer.totalBytes > 0 && (peer.completedBytes || peer.phase !== 'ready')" class="lan-progress">
                <a-progress :aria-label="`${peer.name || peer.ip} 同传进度`" :aria-valuenow="percent(peer.completedBytes, peer.totalBytes)"
                  :percent="percent(peer.completedBytes, peer.totalBytes)" :status="peer.phase === 'done' ? 'success' : peer.phase === 'failed' ? 'exception' : 'normal'" />
                <small>{{ formatPortableSize(peer.completedBytes) }} / {{ formatPortableSize(peer.totalBytes) }}</small>
              </div>
            </li>
          </ul>
        </section>
        <template v-if="peerList.length">
          <div class="lan-row">
            <strong>传输方式</strong>
            <a-radio-group v-model:value="topology" aria-label="同传拓扑" :disabled="!!pending || running" button-style="solid">
              <a-radio-button data-topology="p2p" value="p2p">P2P</a-radio-button>
              <a-radio-button data-topology="chain" value="chain">手拉手</a-radio-button>
            </a-radio-group>
            <span class="hint">以安装回执为准，传输完成不代表已安装。</span>
          </div>
          <section v-if="topology === 'chain' && plans.length" class="lan-field">
            <p class="hint">{{ ['发送端', ...plans.map(({ name, ip }) => name || ip)].join(' → ') }}</p>
            <ol v-if="orderedPeers.length > 1" class="lan-list" aria-label="手拉手顺序">
              <li v-for="(peer, index) in orderedPeers" :key="peer.id" class="lan-row lan-order">
                <a-tag color="blue">{{ index + 1 }}</a-tag>
                <span class="lan-order-name">{{ peer.name || peer.ip }}</span>
                <a-button size="small" :aria-label="`上移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === 0" @click="movePeer(index, -1)"><ArrowUpOutlined />上移</a-button>
                <a-button size="small" :aria-label="`下移 ${peer.name || peer.ip}`" :disabled="!!pending || running || index === orderedPeers.length - 1" @click="movePeer(index, 1)"><ArrowDownOutlined />下移</a-button>
              </li>
            </ol>
          </section>
        </template>
      </template>

      <section v-if="snapshot?.role === 'receiver' && !running && !inspectionFailed && (!receipt || snapshot.offers.length)" class="lan-field">
        <h3>接收邀请</h3>
        <p v-if="!snapshot.offers.length" class="lan-waiting">{{ resuming ? '请让发送端重新发送邀请，接受后可从断点继续。' : '请在发送端点击「发现终端」，选中本机并发送邀请。收到邀请后，请先核对指纹。' }}</p>
        <ul v-else class="lan-list" aria-label="接收邀请">
          <li v-for="offer in snapshot.offers" :key="offer.id" class="lan-device">
            <strong>{{ offer.sender }} · {{ offer.ip }}</strong>
            <p>{{ adding ? '新系统' : formatLanRevision(snapshot.revision) }} → {{ offer.revision > 0 ? formatLanRevision(offer.revision) : 'V0' }} · {{ formatLanAction(offer.action) }}<template v-if="offer.behind"> · 落后 {{ offer.behind }} 个修订</template></p>
            <p class="hint">{{ formatLanEstimate(offer.action, offer.totalBytes) }}。接受后将传输并安装映像，不会自动重启。</p>
            <p v-if="offer.fingerprint" class="lan-fingerprint">请与发送端核对来源指纹：<code>{{ offer.fingerprint }}</code></p>
            <a-alert v-else type="warning" show-icon message="尚未提供来源指纹，不能接受此邀请。" />
            <div class="lan-row">
              <a-button danger :disabled="!!pending || running" @click="run('reject', { offerId: offer.id })">拒绝邀请</a-button>
              <a-button type="primary" data-action="lan-accept" :disabled="receiveBlocked || !!pending || running || !offer.fingerprint || !isLanTransferAction(offer.action)" @click="run('accept', { offerId: offer.id })">{{ resuming ? '核对指纹并续传' : '核对指纹并接受' }}</a-button>
            </div>
          </li>
        </ul>
      </section>
      <a-button v-if="!inspectionPending && !adding && !linuxInstance && snapshot && canRegisterLanReference(snapshot)" data-action="lan-reference" :disabled="!!pending || running" @click="run('reference', {})">登记参考映像 V1 r1</a-button>
      <a-button v-if="snapshot && canDiscardLanStaging(snapshot)" danger data-action="lan-discard" :disabled="!!pending" @click="run('discard', {})">清除接收暂存</a-button>
      <p v-if="pending && pending !== 'status'" class="hint" role="status">正在等待本机确认…</p>
    </div>
    <footer class="lan-row lan-footer">
      <a-button v-if="!setupVisible && !foreignSession" type="text" :disabled="!!pending" @click="run('status', {})">
        <template #icon><ReloadOutlined /></template>刷新状态
      </a-button>
      <span v-if="snapshot?.role === 'sender' && peerList.length" class="hint">已选 {{ plans.length }} 台</span>
      <a-button v-if="inMode" class="lan-push" data-action="lan-leave" :disabled="!!pending" @click="run('leave', {})">退出同传</a-button>
      <a-button v-else class="lan-push" data-action="lan-back" :disabled="!!pending || running" @click="finish">{{ backLabel ?? '返回系统选单' }}</a-button>
      <a-button v-if="setupVisible" type="primary" data-action="lan-enter" :loading="pending === 'enter'" :disabled="!!pending || !canEnter" @click="enter">
        {{ role === 'receiver' ? '等待接收' : role === 'sender' ? '进入发送模式' : '进入同传模式' }}
      </a-button>
      <a-button v-else-if="inMode && running && !inspecting" data-action="lan-cancel" :disabled="!!pending" @click="run('cancel', {})">暂停任务／保留断点</a-button>
      <a-button v-else-if="snapshot?.role === 'sender' && peerList.length && !running" type="primary" data-action="lan-send" :disabled="!!pending || !plans.length" @click="send">
        <template #icon><SendOutlined /></template>{{ resuming ? '确认续传' : '发送邀请' }}
      </a-button>
    </footer>
  </section>
</template>

<style scoped>
.lan-panel { display: flex; flex-direction: column; min-width: 0; max-height: 69vh; color: #1f2937; }
.lan-body { display: grid; grid-template-columns: minmax(0, 1fr); gap: 16px; min-height: 0; overflow-y: auto; overflow-wrap: anywhere; padding: 8px 4px 16px; }
.lan-field, .lan-device, .lan-summary { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; }
.lan-row { display: flex; flex-wrap: wrap; align-items: center; gap: 8px; }
.lan-push { margin-inline-start: auto; }
.lan-row :deep(.ant-tag) { margin-inline-end: 0; }
h3, p { margin: 0; }
h3 { font-size: 14px; font-weight: 600; }
.hint, small { color: #596579; font-size: 13px; }
.lan-nic, .lan-ip { flex: 1 1 160px; min-width: 0; }
.lan-summary, .lan-waiting { padding: 12px 14px; border-radius: 10px; background: #f5f8fc; }
.lan-waiting { color: #596579; text-align: center; padding-block: 22px; }
.lan-list { display: grid; grid-template-columns: minmax(0, 1fr); gap: 8px; padding: 0; margin: 0; list-style: none; }
.lan-device { padding: 12px; border: 1px solid #e1e6ef; border-radius: 8px; gap: 5px; }
.lan-device.selected { border-color: #91caff; background: #f5faff; }
.lan-order { padding: 6px 8px; background: #f5f8fc; border-radius: 6px; }
.lan-order-name { flex: 1; min-width: 0; }
.lan-progress { display: grid; gap: 2px; }
.lan-progress :deep(.ant-progress) { margin: 0; line-height: 1; }
.lan-fingerprint { font-size: 13px; overflow-wrap: anywhere; }
.lan-fingerprint summary { cursor: pointer; color: #596579; }
.lan-fingerprint code { user-select: text; }
.lan-complete { color: #237804; font-weight: 600; }
.lan-footer { flex-shrink: 0; padding-top: 14px; border-top: 1px solid #edf0f5; }
</style>
