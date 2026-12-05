<script setup lang="ts">
import { computed, onMounted, ref } from "vue";
import { hasText, isRecord, isUniqueList, maintenanceError, requestMaintenance } from "./maintenance";
import type { MaintenanceOperation } from "./maintenance";
import type { CloudOSRuntimeApi, CloudOSSystem } from "./types";
import AddSystemPanel from "./AddSystemPanel.vue";
const props = defineProps<{runtime: CloudOSRuntimeApi;canAdd:boolean;initialId?:string}>();
const legacy = ref(false);
const usePool = computed(() => props.canAdd && !legacy.value);
const adding=ref(false),notice=ref("");
function added(name:string, instanceId:string){adding.value=false;selected.value=instanceId;notice.value=`已添加 ${name}。返回启动选单即可查看。`;refresh();}
const emit=defineEmits<{close:[];choose:[id:string]}>();
const startup = ref<CloudOSSystem[]>([]), startupError = ref(""), loadingStartup = ref(false);
async function refreshStartup() {
  loadingStartup.value = true; startupError.value = ""; startup.value = [];
  try {
    const result = await props.runtime.discover();
    if (!("systems" in result)) throw new Error(result.message);
    startup.value = result.systems;
  } catch (err) { startupError.value = maintenanceError(err); }
  finally { loadingStartup.value = false; }
}
type Row={instanceId:string;name:string;osType:string;version:string;canDelete:boolean;bootable:boolean;bootReason:string;deleteReason:string};
function row(value:unknown): value is Row {return isRecord(value) && typeof value.instanceId==="string" && /^[a-f0-9]{32}$/.test(value.instanceId) && hasText(value.name) && typeof value.canDelete==="boolean" && typeof value.bootable==="boolean" && typeof value.osType==="string" && typeof value.version==="string" && typeof value.bootReason==="string" && typeof value.deleteReason==="string";}
const rows=ref<Row[]>([]), selected=ref(props.initialId ?? ""), preferred=ref(""), newName=ref(""), confirmDelete=ref(false), busy=ref(false), message=ref("");
const current=computed(()=>rows.value.find(x=>x.instanceId===selected.value));
function select(){newName.value=current.value?.name||"";confirmDelete.value=false;}
type SystemOperation = Extract<MaintenanceOperation, `systems-${string}`>;
const poolOperations = {"systems-list":"pool-list", "systems-rename":"pool-rename", "systems-delete":"pool-delete"} as const;
async function request(op:SystemOperation,args:Record<string,unknown>={}) {
  if (busy.value) return; busy.value=true; message.value="";
  try {
    const operation = usePool.value && op !== "systems-default" ? poolOperations[op] : op;
    const data=await requestMaintenance(operation,args);
    if (!isRecord(data)||data.schemaVersion!==1||typeof data.defaultInstanceId!=="string"||!isUniqueList(data.systems,row,x=>x.instanceId)) throw new Error("实例目录回执无效。");
    rows.value=data.systems;preferred.value=data.defaultInstanceId;if(!current.value)selected.value="";select();
  } catch(err){rows.value=[];selected.value="";message.value=maintenanceError(err);} finally {busy.value=false;}
}
function refresh() { void refreshStartup(); void request("systems-list"); }
function switchCatalog() {
  legacy.value = !legacy.value;
  rows.value = [];
  selected.value = "";
  select();
  void request("systems-list");
}
onMounted(refresh);
</script>
<template><main class="maintenance-screen"><section class="maintenance-card"><h1>管理系统</h1>
  <AddSystemPanel v-if="adding" @added="added" @close="adding=false" />
  <template v-else><button v-if="usePool" data-action="add-system" :disabled="busy" @click="adding=true;notice=''">从移动盘添加系统</button><p role="status">{{notice}}</p>
  <h2>启动选单</h2>
  <p v-if="loadingStartup" role="status">正在查找本机系统…</p><p v-else-if="startupError" role="alert">{{startupError}}</p>
  <p v-else-if="!startup.length">没有已登记到启动选单的系统。</p>
  <button v-for="system in startup" :key="system.id" type="button" :data-system-id="system.id" :disabled="busy" @click="emit('choose',system.id)">{{system.name}} · {{system.osType}} · 选择此系统</button>
  <p>添加系统会保留现有系统；更新同一母版请使用首页的映像管理。</p>
  <button v-if="canAdd" type="button" :disabled="busy" @click="switchCatalog">{{ legacy ? '查看移动盘导入的系统' : '查看旧版实例目录' }}</button>
  <label v-if="rows.length">{{ usePool ? '已导入系统' : '独立登记的实例' }}<select aria-label="选择要管理的系统" v-model="selected" :disabled="busy" @change="select"><option value="">请选择系统</option><option v-for="item in rows" :key="item.instanceId" :value="item.instanceId">{{item.name}} · {{item.osType}} {{item.version}} · {{item.instanceId.slice(-8)}} {{!usePool && preferred===item.instanceId?'（目录默认）':''}}</option></select></label>
  <template v-if="current"><p v-if="!current.bootable">原生启动未就绪：{{ current.bootReason }}</p>
    <label>名称<input v-model="newName" :disabled="busy" maxlength="80" /></label><button :disabled="busy || !newName.trim()" @click="request('systems-rename',{instanceId:selected,name:newName.trim()})">保存名称</button>
    <button v-if="!usePool" :disabled="busy || preferred===selected" @click="request('systems-default',{instanceId:selected})">设为目录默认项</button>
    <label v-if="current.canDelete"><input type="checkbox" v-model="confirmDelete" :disabled="busy" />确认删除此实例及专属映像：{{ current.name }}（{{ selected }}）</label>
    <p v-else>{{current.deleteReason}}</p><button data-action="delete-instance" :disabled="busy || !current.canDelete || !confirmDelete" @click="request('systems-delete',{instanceId:selected})">删除所选实例</button>
  </template><p role="status">{{message}}</p><button :disabled="busy || loadingStartup" @click="refresh">刷新</button><button :disabled="busy" @click="emit('close')">返回</button></template></section></main></template>
