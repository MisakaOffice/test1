<script setup lang="ts">
import { Button as AButton, InputPassword as AInputPassword, Modal as AModal } from "ant-design-vue";
import { LockOutlined, UserOutlined } from "@ant-design/icons-vue";
import { useAdminAuth } from "./useAdminAuth";

const { loginOpen, password, busy, error, submitAdminLogin, closeAdminLogin } = useAdminAuth();
</script>

<template>
  <a-modal v-if="loginOpen" :open="loginOpen" title="管理员登录" centered :width="420" :footer="null" :get-container="false"
    wrap-class-name="admin-login-dialog" :closable="!busy" :mask-closable="!busy" :keyboard="!busy"
    @cancel="closeAdminLogin">
    <form class="admin-login-form" @submit.prevent="submitAdminLogin">
      <div class="admin-login-account">
        <UserOutlined />
        <span>账号：admin（管理员）</span>
      </div>
      <label class="admin-login-label" for="cloudos-admin-password">管理员密码</label>
      <a-input-password id="cloudos-admin-password" v-model:value="password" size="large" :disabled="busy"
        placeholder="请输入管理员密码" autocomplete="current-password" data-admin-password>
        <template #prefix><LockOutlined /></template>
      </a-input-password>
      <p v-if="error" class="admin-login-error" role="alert">{{ error }}</p>
      <div class="admin-login-actions">
        <a-button size="large" :disabled="busy" data-admin-cancel @click="closeAdminLogin">取消</a-button>
        <a-button type="primary" html-type="submit" size="large" :loading="busy" :disabled="busy || !password" data-admin-submit>
          登录并继续
        </a-button>
      </div>
    </form>
  </a-modal>
</template>

<style scoped>
.admin-login-form { display: grid; gap: 12px; padding-top: 4px; }
.admin-login-account { display: flex; align-items: center; gap: 8px; padding: 10px 14px; border-radius: 8px; background: #f0f6ff; color: #1e40af; font-weight: 500; }
.admin-login-label { color: #334155; font-size: 0.9rem; }
.admin-login-error { margin: 0; color: #cf1322; font-size: 0.88rem; }
.admin-login-actions { display: flex; justify-content: flex-end; gap: 10px; margin-top: 8px; }
</style>
