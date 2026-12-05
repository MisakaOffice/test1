<script setup lang="ts">
import { onMounted, ref, watch } from "vue";
import { hasText, isByteCount, isRecord, isUniqueList, maintenanceError, requestMaintenance } from "./maintenance";
const emit=defineEmits<{close:[];added:[name:string,instanceId:string]}>();
const devices=ref<{id:string;label:string}[]>([]), files=ref<{name:string;sizeBytes:number}[]>([]);
const device=ref(""),file=ref(""),name=ref(""),busy=ref(false),error=ref("");
const preview=ref<{token:string;sourceSystem:string;slot:string;bytes:number;bootNote:string}>();
watch([device,file,name],()=>{preview.value=undefined;error.value=""},{flush:"sync"});
async function loadDevices(){busy.value=true;error.value="";device.value=file.value="";devices.value=[];files.value=[];
  try{const data=await requestMaintenance("pool-devices");if(!isUniqueList(data,(item):item is {id:string;label:string}=>isRecord(item)&&hasText(item.id)&&typeof item.label==="string",item=>item.id))throw new Error("移动盘清单无效"); devices.value=data;}catch(err){error.value=maintenanceError(err)}finally{busy.value=false}}
async function loadFiles(){file.value="";files.value=[];if(!device.value)return;busy.value=true;try{const data=await requestMaintenance("pool-files",{device:device.value});if(!isUniqueList(data,(item):item is {name:string;sizeBytes:number}=>isRecord(item)&&hasText(item.name)&&isByteCount(item.sizeBytes),item=>item.name))throw new Error("映像清单无效");files.value=data;}catch(err){error.value=maintenanceError(err)}finally{busy.value=false}}
async function apply(confirm:boolean){if(busy.value||!device.value||!file.value||!name.value.trim())return;const args={device:device.value,file:file.value,name:name.value.trim()},receipt=preview.value;preview.value=undefined;error.value="";busy.value=true;
  try{if(confirm){if(!receipt)return;const data=await requestMaintenance("pool-add",{...args,token:receipt.token});if(!isRecord(data)||data.name!==args.name||typeof data.instanceId!=="string"||!/^[a-f0-9]{32}$/.test(data.instanceId))throw new Error("未收到新实例登记回执，请刷新列表");emit("added",args.name,data.instanceId);}
  else{const data=await requestMaintenance("pool-preview",args);if(!isRecord(data)||!hasText(data.token)||!hasText(data.sourceSystem)||!hasText(data.slot)||!isByteCount(data.bytes))throw new Error("预览信息无效");preview.value={token:data.token,sourceSystem:data.sourceSystem,slot:data.slot,bytes:data.bytes,bootNote:typeof data.bootNote==="string"?data.bootNote:""}}}catch(err){error.value=maintenanceError(err)}finally{busy.value=false}}
onMounted(loadDevices);
</script>
<template><section class="maintenance-form"><h2>从移动盘添加 Windows 系统</h2><p>选择 CloudOS 便携映像包，将基线复制到内部映像盘。不替换现有系统；未配置原生引导的实例不可启动。</p>
<label>移动盘<select aria-label="导入移动盘" v-model="device" :disabled="busy" @change="loadFiles"><option disabled value="">请选择移动盘</option><option v-for="item in devices" :key="item.id" :value="item.id">{{item.label||item.id}}</option></select></label>
<label>映像文件<select aria-label="导入文件" v-model="file" :disabled="busy"><option disabled value="">请选择便携包</option><option v-for="item in files" :key="item.name">{{item.name}}</option></select></label>
<label>新系统名称<input v-model="name" aria-label="新系统名称" maxlength="80" :disabled="busy" /></label>
<p v-if="!busy && !error && !devices.length">未检测到可用的移动盘。插入 U 盘或移动硬盘后重新检测。</p>
<p v-else-if="device && !busy && !error && !files.length">未找到 CloudOS 便携映像。请将 .cloudos.qcow2 或分卷包的 .cloudos.index 放在所选卷的根目录。</p>
<p v-if="preview">源系统：{{preview.sourceSystem}} · {{preview.slot}} · 映像大小：{{(preview.bytes/1024**3).toFixed(2)}} GiB</p>
<p v-if="preview?.bootNote">{{ preview.bootNote }}</p>
<button v-if="!preview" data-action="preview-add" :disabled="busy||!file||!name.trim()" @click="apply(false)">预览新增系统</button><button v-else data-action="confirm-add" :disabled="busy" @click="apply(true)">确认作为独立系统添加</button>
<p v-if="busy" role="status">正在处理，请勿拔盘。</p><p v-if="error" role="alert">{{error}}</p><button :disabled="busy" @click="loadDevices">重新检测移动盘</button><button :disabled="busy" @click="emit('close')">返回</button></section></template>
