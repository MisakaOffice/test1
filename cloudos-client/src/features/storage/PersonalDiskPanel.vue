<script setup lang="ts">
import { Button as AButton, Input as AInput, Space as ASpace } from "ant-design-vue";

export type DataDiskItem = { diskId: string; name: string; osType: string; format: string; capacityBytes: number; boundInstanceId?: string };
defineProps<{
  disks: DataDiskItem[]; instanceId: string; osType: string; disabled: boolean;
  canCreate: boolean; canBind: boolean; canUnbind: boolean;
}>();
const name = defineModel<string>("name", { required: true });
const emit = defineEmits<{ create: []; bind: [disk: DataDiskItem, bind: boolean] }>();
</script>

<template>
  <section class="personal-disks" data-section="personal-datadisk">
    <span>个人数据盘按需创建，绑定后随系统加载。还原、解绑或删除系统不会删除个人盘。</span>
    <div v-if="canCreate" class="new-disk">
      <a-input v-model:value="name" placeholder="新建个人数据盘名称" :maxlength="64" :disabled="disabled" data-field="datadisk-name" />
      <a-button data-action="datadisk-create" :disabled="disabled || !name.trim()" @click="emit('create')">创建个人盘</a-button>
    </div>
    <a-space v-for="disk in disks.filter(item => item.osType === osType.toLowerCase())" :key="disk.diskId" wrap>
      <span>{{ disk.name }} ({{ Math.round(disk.capacityBytes / 1048576) }} MiB)</span>
      <a-button v-if="disk.boundInstanceId === instanceId && canUnbind" size="small" data-action="datadisk-unbind" :disabled="disabled" @click="emit('bind', disk, false)">解绑</a-button>
      <a-button v-else-if="!disk.boundInstanceId && canBind" size="small" type="primary" data-action="datadisk-bind" :disabled="disabled" @click="emit('bind', disk, true)">绑定到此实例</a-button>
      <span v-else-if="disk.boundInstanceId">{{ disk.boundInstanceId === instanceId ? '已绑定' : '已绑定其他实例' }}</span>
    </a-space>
  </section>
</template>

<style scoped>
.personal-disks { display: grid; gap: 12px; }
.new-disk { display: flex; gap: 8px; }
</style>
