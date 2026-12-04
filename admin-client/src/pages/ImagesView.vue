<template>
  <div class="page image-repository-page">
    <div class="toolbar">
      <div>
        <div class="page-eyebrow">CLOUDOS IMAGE REPOSITORY</div>
        <h2>本地镜像仓库</h2>
        <p class="muted">管理已登记的系统镜像与可分发版本。镜像文件仍由后端仓库负责存储和校验。</p>
      </div>
      <div class="toolbar-actions">
        <a-button type="primary" data-action="create-image" @click="showCreate = true">登记镜像</a-button>
        <a-button :loading="loading" data-action="refresh-images" @click="load">刷新</a-button>
      </div>
    </div>

    <div class="repository-nav" role="tablist" aria-label="镜像仓库导航">
      <button class="repository-nav-item" :class="{ active: activeTab === 'images' }" type="button" role="tab" :aria-selected="activeTab === 'images'" @click="activeTab = 'images'">镜像目录 <span>{{ images.length }}</span></button>
      <button class="repository-nav-item" :class="{ active: activeTab === 'versions' }" type="button" role="tab" :aria-selected="activeTab === 'versions'" @click="activeTab = 'versions'">镜像版本 <span>{{ versions.length }}</span></button>
    </div>

    <a-alert v-if="loadError" type="error" show-icon :message="loadError" closable @close="loadError = ''" />

    <section v-if="activeTab === 'images'" class="repository-section">
      <div class="repository-summary-grid">
        <div class="repository-summary-card"><span class="repository-summary-label">镜像数量</span><strong>{{ images.length }}</strong><span class="muted">已登记到控制台</span></div>
        <div class="repository-summary-card"><span class="repository-summary-label">版本数量</span><strong>{{ versions.length }}</strong><span class="muted">QCOW2 / 后端仓库版本</span></div>
        <div class="repository-summary-card"><span class="repository-summary-label">默认镜像</span><strong>{{ defaultImage?.name || "未设置" }}</strong><span class="muted">由终端策略实际决定</span></div>
      </div>

      <a-table :columns="imageColumns" :data-source="images" row-key="id" :loading="loading">
        <template #bodyCell="{ column, record }">
          <template v-if="column.key === 'os_type'"><a-tag color="blue">{{ record.os_type }}</a-tag></template>
          <template v-else-if="column.key === 'versions'">{{ imageVersions(record.id).length }} 个版本</template>
          <template v-else-if="column.key === 'actions'"><div class="table-actions"><a-button size="small" data-action="view-details" @click="openDetails(record)">详情</a-button><a-button size="small" @click="publish(record.id)">发布</a-button></div></template>
        </template>
      </a-table>
      <a-empty v-if="!loading && images.length === 0" description="本地仓库暂无镜像" />
    </section>

    <section v-else class="repository-section">
      <div class="section-heading-row"><div><h3>镜像版本</h3><p class="muted">查看版本文件、校验值、启动方式和发布状态。</p></div></div>
      <a-table :columns="versionColumns" :data-source="versions" row-key="id" :loading="loading">
        <template #bodyCell="{ column, record }">
          <a-tag v-if="column.key === 'status'" :color="statusColor(record.status)">{{ record.status }}</a-tag>
          <span v-else-if="column.key === 'size'">{{ formatBytes(record.actual_size) }} / {{ formatBytes(record.virtual_size) }}</span>
          <span v-else-if="column.key === 'sha256'" class="hash-value">{{ record.sha256 || "未提供" }}</span>
        </template>
      </a-table>
      <a-empty v-if="!loading && versions.length === 0" description="本地仓库暂无镜像版本" />
    </section>

    <a-modal v-model:open="showCreate" title="登记本地镜像" ok-text="登记" cancel-text="取消" @ok="create">
      <a-form layout="vertical">
        <a-form-item label="名称"><a-input v-model:value="form.name" /></a-form-item>
        <a-form-item label="系统类型"><a-select v-model:value="form.os_type" :options="osOptions" /></a-form-item>
        <a-form-item label="版本"><a-input v-model:value="form.version" /></a-form-item>
        <a-form-item label="QCOW2 文件路径"><a-input v-model:value="form.file_path" /></a-form-item>
        <a-form-item label="SHA256"><a-input v-model:value="form.sha256" /></a-form-item>
      </a-form>
      <p class="muted form-hint">登记只提交元数据；实际文件校验、转换和分发由后端处理。</p>
    </a-modal>

    <a-modal v-model:open="detailsOpen" title="镜像详情" :footer="null">
      <template v-if="selectedImage">
        <h3 class="modal-title">镜像详情</h3>
        <div class="image-detail-header"><div><h3>{{ selectedImage.name }}</h3><p class="muted">{{ selectedImage.description || "未填写描述" }}</p></div><a-tag color="blue">{{ selectedImage.os_type }}</a-tag></div>
        <a-descriptions bordered :column="1" size="small"><a-descriptions-item label="镜像 ID">{{ selectedImage.id }}</a-descriptions-item><a-descriptions-item label="创建时间">{{ selectedImage.created_at }}</a-descriptions-item><a-descriptions-item label="版本数量">{{ imageVersions(selectedImage.id).length }}</a-descriptions-item></a-descriptions>
        <h4 class="detail-subheading">关联版本</h4>
        <div v-if="imageVersions(selectedImage.id).length" class="detail-version-list"><div v-for="version in imageVersions(selectedImage.id)" :key="version.id" class="detail-version-row"><div><strong>{{ version.version }}</strong><span class="muted">{{ version.format }} · {{ version.boot_modes }} · {{ version.status }}</span><span class="muted">{{ version.file_path }}</span><span class="muted">SHA256: {{ version.sha256 || "未提供" }}</span></div><span class="muted">{{ formatBytes(version.actual_size) }}</span></div></div>
        <a-empty v-else description="暂无关联版本" />
        <div class="image-detail-actions"><a-button data-action="set-default-image" @click="unsupportedAction('设置默认镜像')">设为默认</a-button><a-button data-action="export-image" @click="unsupportedAction('导出镜像')">导出</a-button><a-button danger data-action="delete-image" @click="unsupportedAction('删除镜像')">删除</a-button></div>
        <p class="detail-capability-note">当前 API 未提供这些操作的后端接口，点击后不会伪造成功状态。</p>
      </template>
    </a-modal>
  </div>
</template>

<script setup lang="ts">
import { message } from "ant-design-vue";
import { computed, onMounted, reactive, ref } from "vue";
import type { Image, ImageVersion } from "../api/types";
import { useSessionStore } from "../stores/session";

const session = useSessionStore();
const loading = ref(false);
const loadError = ref("");
const showCreate = ref(false);
const detailsOpen = ref(false);
const activeTab = ref<"images" | "versions">("images");
const selectedImage = ref<Image>();
const images = ref<Image[]>([]);
const versions = ref<ImageVersion[]>([]);
const form = reactive({ name: "Windows 10 Office", os_type: "windows10", description: "", version: "v1", format: "qcow2", file_path: "images/windows10-office.qcow2", sha256: "", boot_modes: "UEFI", partition_table: "GPT" });
const osOptions = [{ label: "Windows 10", value: "windows10" }, { label: "Windows 11", value: "windows11" }, { label: "Ubuntu LTS", value: "ubuntu" }];
const imageColumns = [{ title: "名称", dataIndex: "name", key: "name" }, { title: "系统", dataIndex: "os_type", key: "os_type" }, { title: "说明", dataIndex: "description", key: "description" }, { title: "版本", key: "versions" }, { title: "创建时间", dataIndex: "created_at", key: "created_at" }, { title: "操作", key: "actions" }];
const versionColumns = [{ title: "镜像 ID", dataIndex: "image_id", key: "image_id" }, { title: "版本", dataIndex: "version", key: "version" }, { title: "格式", dataIndex: "format", key: "format" }, { title: "文件", dataIndex: "file_path", key: "file_path" }, { title: "容量（实际/虚拟）", key: "size" }, { title: "SHA256", key: "sha256" }, { title: "状态", key: "status" }];
const defaultImage = computed(() => undefined as Image | undefined);

function imageVersions(imageId: number): ImageVersion[] { return versions.value.filter((version) => version.image_id === imageId); }
async function load(): Promise<void> { loading.value = true; loadError.value = ""; try { const [loadedImages, loadedVersions] = await Promise.all([session.api.images(), session.api.imageVersions()]); images.value = loadedImages; versions.value = loadedVersions; } catch (error) { loadError.value = error instanceof Error ? error.message : String(error); } finally { loading.value = false; } }
async function create(): Promise<void> { try { await session.api.createImage(form); showCreate.value = false; message.success("镜像记录已创建"); await load(); } catch (error) { message.error(error instanceof Error ? error.message : String(error)); } }
async function publish(id: number): Promise<void> { try { await session.api.publishImage(id); message.success("镜像已发布"); await load(); } catch (error) { message.error(error instanceof Error ? error.message : String(error)); } }
function openDetails(image: Image): void { selectedImage.value = image; detailsOpen.value = true; }
function unsupportedAction(action: string): void { message.info(`${action}暂未提供后端接口，未执行任何操作`); }
function formatBytes(value: number): string { if (!value) return "-"; const units = ["B", "KB", "MB", "GB", "TB"]; let size = value; let unitIndex = 0; while (size >= 1024 && unitIndex < units.length - 1) { size /= 1024; unitIndex += 1; } return `${size.toFixed(unitIndex === 0 ? 0 : 1)} ${units[unitIndex]}`; }
function statusColor(status: string): string { if (status === "published") return "green"; if (status === "failed") return "red"; if (status === "draft") return "orange"; return "blue"; }
onMounted(load);
</script>
