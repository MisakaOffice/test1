<script setup lang="ts">
import { computed, onBeforeUnmount, onMounted, ref, watch } from "vue";
import { Alert, Button, Descriptions, Input, Space, Typography } from "ant-design-vue";
import { CheckOutlined, EyeOutlined, LoadingOutlined, ReloadOutlined, RollbackOutlined, UsbOutlined } from "@ant-design/icons-vue";
import { hasText, isByteCount, isRecord, isUniqueList } from "../../contracts/maintenance";
import { maintenanceError, requestMaintenance } from "../../adapters/maintenance";
const emit=defineEmits<{close:[];added:[name:string,instanceId:string,storageOnly?:boolean]}>();
const devices=ref<{id:string;label:string}[]>([]), files=ref<{name:string;sizeBytes:number}[]>([]);
const device=ref(""),file=ref(""),name=ref(""),busy=ref(false),error=ref("");
const preview=ref<{token:string;sourceSystem:string;slot:string;bytes:number;bootNote:string;storageOnly?:boolean}>();
const importing=ref<{bytes:number;started:number}>(),now=ref(Date.now());
let ticker:ReturnType<typeof setInterval>|undefined;
function stopTicker(){if(ticker)clearInterval(ticker);ticker=undefined;importing.value=undefined}
onBeforeUnmount(stopTicker);
function clock(seconds:number){const value=Math.max(0,Math.round(seconds));return `${Math.floor(value/60)}:${String(value%60).padStart(2,"0")}`}
const importStatus=computed(()=>{if(!importing.value)return "";const gib=importing.value.bytes/1024**3;
  return `正在复制并校验 ${gib.toFixed(2)} GiB，已用时 ${clock((now.value-importing.value.started)/1000)}。预计 USB 3.0 约 ${Math.max(1,Math.ceil(gib*1024/60/60))} 分钟、USB 2.0 约 ${Math.max(1,Math.ceil(gib*1024/16/60))} 分钟；请勿拔盘或关机。`});
watch([device,file,name],()=>{preview.value=undefined;error.value=""},{flush:"sync"});
async function loadDevices(){busy.value=true;error.value="";device.value=file.value="";devices.value=[];files.value=[];
  try{const data=await requestMaintenance("pool-devices");if(!isUniqueList(data,(item):item is {id:string;label:string}=>isRecord(item)&&hasText(item.id)&&typeof item.label==="string",item=>item.id))throw new Error("移动盘清单无效"); devices.value=data;}catch(err){error.value=maintenanceError(err)}finally{busy.value=false}}
async function loadFiles(){file.value="";files.value=[];if(!device.value)return;busy.value=true;try{const data=await requestMaintenance("pool-files",{device:device.value});if(!isUniqueList(data,(item):item is {name:string;sizeBytes:number}=>isRecord(item)&&hasText(item.name)&&isByteCount(item.sizeBytes),item=>item.name))throw new Error("映像清单无效");files.value=data;}catch(err){error.value=maintenanceError(err)}finally{busy.value=false}}
async function apply(confirm:boolean){if(busy.value||!device.value||!file.value||!name.value.trim())return;const args={device:device.value,file:file.value,name:name.value.trim()},receipt=preview.value;preview.value=undefined;error.value="";busy.value=true;
  try {
    if (confirm) {
      if (!receipt) return;
      importing.value={bytes:receipt.bytes,started:Date.now()};now.value=Date.now();ticker=setInterval(()=>{now.value=Date.now()},1000);
      const data = await requestMaintenance("pool-add", { ...args, token: receipt.token });
      if (!isRecord(data) || data.name !== args.name || typeof data.instanceId !== "string" || !/^[a-f0-9]{32}$/.test(data.instanceId)) throw new Error("未收到新实例登记回执，请刷新列表");
      if (data.storageOnly !== receipt.storageOnly) throw new Error("导入回执与预览的启动条件不符，请刷新列表核实，勿重复导入。");
      emit("added", args.name, data.instanceId, receipt.storageOnly);
    } else {
      const data = await requestMaintenance("pool-preview", args);
      if (!isRecord(data) || !hasText(data.token) || !hasText(data.sourceSystem) || !hasText(data.slot) || !isByteCount(data.bytes) ||
        (data.storageOnly !== undefined && typeof data.storageOnly !== "boolean")) throw new Error("预览信息无效");
      preview.value = { token: data.token, sourceSystem: data.sourceSystem, slot: data.slot, bytes: data.bytes,
        bootNote: typeof data.bootNote === "string" ? data.bootNote : "", storageOnly: data.storageOnly };
    }
  } catch (err) { error.value = maintenanceError(err); } finally { stopTicker(); busy.value = false; }
}
onMounted(loadDevices);
</script>
<template>
  <section class="add-system">
    <div class="add-system-header">
      <Typography.Title :level="5" class="add-system-title"><UsbOutlined class="add-system-icon" /> 从移动盘添加系统</Typography.Title>
      <Typography.Text type="secondary">选择 CloudOS 便携映像包，将还原点复制到内部映像盘。不替换现有系统；未配置原生引导的实例不可启动。</Typography.Text>
    </div>

    <div class="add-system-fields">
      <label class="add-system-field">
        <span class="add-system-label">移动盘</span>
        <select class="add-system-select" aria-label="导入移动盘" v-model="device" :disabled="busy" @change="loadFiles"><option disabled value="">请选择移动盘</option><option v-for="item in devices" :key="item.id" :value="item.id">{{item.label||item.id}}</option></select>
      </label>
      <label class="add-system-field">
        <span class="add-system-label">映像文件</span>
        <select class="add-system-select" aria-label="导入文件" v-model="file" :disabled="busy"><option disabled value="">请选择便携包</option><option v-for="item in files" :key="item.name">{{item.name}}</option></select>
      </label>
      <label class="add-system-field">
        <span class="add-system-label">新系统名称</span>
        <Input v-model:value="name" aria-label="新系统名称" :maxlength="80" :disabled="busy" placeholder="例如：教学系统 2026" />
      </label>
    </div>

    <Alert v-if="!busy && !error && !devices.length" type="info" show-icon message="未检测到可用的移动盘。插入 U 盘或移动硬盘后重新检测。" />
    <Alert v-else-if="device && !busy && !error && !files.length" type="info" show-icon message="未找到 CloudOS 便携映像。请将 .cloudos.qcow2 或分卷包的 .cloudos.index 放在所选卷的根目录。" />

    <Alert v-if="preview?.storageOnly" type="warning" show-icon message="仅保存映像：当前存储池无法准备 Windows 引导。导入后无法启动，也不会自动启动。" />
    <Descriptions v-if="preview" size="small" bordered :column="1" class="add-system-preview">
      <Descriptions.Item label="源系统">{{preview.sourceSystem}}</Descriptions.Item>
      <Descriptions.Item label="槽位">{{preview.slot}}</Descriptions.Item>
      <Descriptions.Item label="映像大小">{{(preview.bytes/1024**3).toFixed(2)}} GiB</Descriptions.Item>
      <Descriptions.Item v-if="preview.bootNote" label="启动说明">{{ preview.bootNote }}</Descriptions.Item>
    </Descriptions>

    <p v-if="busy" role="status" class="add-system-status" data-field="import-status"><LoadingOutlined /> {{ importStatus || "正在处理，请勿拔盘。" }}</p>
    <Alert v-if="error" type="error" show-icon :message="error" />

    <Space wrap class="add-system-actions">
      <Button v-if="!preview" type="primary" data-action="preview-add" :disabled="busy||!file||!name.trim()" @click="apply(false)"><template #icon><EyeOutlined /></template>预览新增系统</Button>
      <Button v-else type="primary" data-action="confirm-add" :disabled="busy" @click="apply(true)"><template #icon><CheckOutlined /></template>{{ preview.storageOnly ? "确认仅保存映像（不可启动）" : "确认作为独立系统添加" }}</Button>
      <Button :disabled="busy" @click="loadDevices"><template #icon><ReloadOutlined /></template>重新检测移动盘</Button>
      <Button :disabled="busy" @click="emit('close')"><template #icon><RollbackOutlined /></template><span>返回</span></Button>
    </Space>
  </section>
</template>

<style scoped>
.add-system { display: grid; gap: 16px; min-width: 0; }
.add-system-header { display: grid; gap: 4px; }
.add-system-title.ant-typography { margin: 0; }
.add-system-icon { color: #1677ff; }
.add-system-fields {
  display: grid;
  gap: 12px;
  padding: 16px;
  border: 1px solid #f0f0f0;
  border-radius: 8px;
  background: #fafcff;
}
.add-system-field { display: grid; gap: 6px; min-width: 0; }
.add-system-label { font-size: 13px; color: rgba(0, 0, 0, 0.65); }
.add-system-select {
  width: 100%;
  min-height: 32px;
  padding: 4px 11px;
  border: 1px solid #d9d9d9;
  border-radius: 6px;
  background: #fff;
  color: rgba(0, 0, 0, 0.88);
  font: inherit;
  transition: border-color .2s, box-shadow .2s;
}
.add-system-select:hover:not(:disabled) { border-color: #4096ff; }
.add-system-select:focus-visible { outline: none; border-color: #1677ff; box-shadow: 0 0 0 2px rgba(5, 145, 255, 0.1); }
.add-system-select:disabled { background: rgba(0, 0, 0, 0.04); color: rgba(0, 0, 0, 0.25); cursor: not-allowed; }
.add-system-preview :deep(.ant-descriptions-view) { background: #fff; }
.add-system-status { margin: 0; color: rgba(0, 0, 0, 0.45); }
.add-system-actions { margin-top: 4px; }
</style>
