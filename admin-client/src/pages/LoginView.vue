<template>
  <div class="login-shell">
    <a-card class="login-card" title="TCI 云桌面管理端">
      <a-form layout="vertical" @finish="handleLogin" @submit.prevent>
        <a-form-item label="服务器地址">
          <a-input v-model:value="serverUrl" placeholder="http://127.0.0.1:8080" @blur="saveServer" />
        </a-form-item>
        <a-form-item>
          <a-space>
            <a-button :loading="testing" @click="testConnection">测试连接</a-button>
            <a-tag v-if="connectionState === 'ok'" color="green">已连接</a-tag>
            <a-tag v-if="connectionState === 'failed'" color="red">连接失败</a-tag>
          </a-space>
        </a-form-item>
        <a-form-item label="管理员账号" name="username">
          <a-input v-model:value="username" autocomplete="username" />
        </a-form-item>
        <a-form-item label="密码" name="password">
          <a-input-password v-model:value="password" autocomplete="current-password" />
        </a-form-item>
        <a-alert v-if="error" type="error" :message="error" show-icon style="margin-bottom: 16px" />
        <a-button type="primary" html-type="button" block :loading="loading" @click="handleLogin">登录</a-button>
      </a-form>
    </a-card>
  </div>
</template>

<script setup lang="ts">
import { ref } from "vue";
import { useRouter } from "vue-router";
import { useSessionStore } from "../stores/session";

const router = useRouter();
const session = useSessionStore();
const serverUrl = ref(session.serverUrl);
const username = ref("admin");
const password = ref("admin123");
const loading = ref(false);
const testing = ref(false);
const error = ref("");
const connectionState = ref<"idle" | "ok" | "failed">("idle");

function saveServer(): void {
  session.saveServerUrl(serverUrl.value);
  serverUrl.value = session.serverUrl;
}

async function testConnection(): Promise<void> {
  saveServer();
  testing.value = true;
  error.value = "";
  try {
    await session.testConnection();
    connectionState.value = "ok";
  } catch (err) {
    connectionState.value = "failed";
    error.value = "无法连接到 TCI Server";
  } finally {
    testing.value = false;
  }
}

async function handleLogin(): Promise<void> {
  saveServer();
  loading.value = true;
  error.value = "";
  try {
    await session.login(username.value, password.value);
    await router.push("/app/dashboard");
  } catch (err) {
    error.value = "登录失败，请检查服务器地址、账号和密码";
  } finally {
    loading.value = false;
  }
}
</script>

<style scoped>
.login-shell {
  min-height: 100vh;
  display: grid;
  place-items: center;
  padding: 24px;
  background: #e8edf3;
}

.login-card {
  width: min(420px, 100%);
  border-radius: 8px;
}
</style>
