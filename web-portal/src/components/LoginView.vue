<template>
  <div class="login-page">
    <div class="login-card">
      <div class="login-brand">
        <div class="brand-icon" aria-hidden="true">
          <svg viewBox="0 0 32 32" width="36" height="36" fill="none">
            <rect width="32" height="32" rx="9" fill="#2563EB" />
            <circle cx="16" cy="16" r="5" stroke="#FFFFFF" stroke-width="2.2" />
            <path d="M16 6v3.5M16 22.5V26M6 16h3.5M22.5 16H26" stroke="#FFFFFF" stroke-width="2.2" stroke-linecap="round" />
          </svg>
        </div>
        <div>
          <h1 class="login-title">远程监控工作台</h1>
          <p class="login-subtitle">分散站点与设备管理 · 请输入账号与密码登录</p>
        </div>
      </div>

      <div v-if="errorMsg" class="login-error-banner" role="alert">
        <span>⚠</span>
        <span>{{ errorMsg }}</span>
      </div>

      <form class="login-form" @submit.prevent="handleLogin">
        <div class="form-field">
          <label for="login-account">登录账号</label>
          <input
            id="login-account"
            class="input"
            type="text"
            autocomplete="username"
            v-model.trim="account"
            placeholder="请输入账号，例如 admin"
            required
          />
        </div>

        <div class="form-field">
          <label for="login-password">登录密码</label>
          <div class="password-input-wrap">
            <input
              id="login-password"
              class="input"
              :type="showPassword ? 'text' : 'password'"
              autocomplete="current-password"
              v-model="password"
              placeholder="请输入登录密码"
              required
            />
            <button
              type="button"
              class="pwd-toggle-btn"
              @click="showPassword = !showPassword"
            >
              {{ showPassword ? '隐藏' : '显示' }}
            </button>
          </div>
        </div>

        <button
          type="submit"
          class="btn btn-primary login-submit-btn"
          :disabled="submitting"
        >
          {{ submitting ? '正在验证身份...' : '登录系统' }}
        </button>
      </form>

      <details class="login-role-guide">
        <summary>测试环境角色权限说明</summary>
        <div class="guide-body">
          <div class="guide-row">
            <strong>全局管理员</strong>
            <span>账号 <code>admin</code>（全部站点管理与配置权限）</span>
          </div>
          <div class="guide-row">
            <strong>一区运维专员</strong>
            <span>账号 <code>operator_site_a</code>（仅查看与操作一区站点）</span>
          </div>
          <div class="guide-row">
            <strong>二区运维专员</strong>
            <span>账号 <code>operator_site_b</code>（仅查看与操作二区站点）</span>
          </div>
        </div>
      </details>
    </div>
  </div>
</template>

<script setup>
import { ref } from 'vue';
import { loginWithPassword } from '../store/platformStore.js';

const account = ref('');
const password = ref('');
const showPassword = ref(false);
const submitting = ref(false);
const errorMsg = ref('');

async function handleLogin() {
  if (!account.value || !password.value) {
    errorMsg.value = '请输入登录账号和密码';
    return;
  }
  submitting.value = true;
  errorMsg.value = '';
  try {
    await loginWithPassword(account.value, password.value);
  } catch (err) {
    errorMsg.value = err.message || '账号或密码不正确，请重试';
  } finally {
    submitting.value = false;
  }
}
</script>

<style scoped>
.login-page {
  min-height: 100vh;
  display: flex;
  align-items: center;
  justify-content: center;
  padding: 24px;
  background: linear-gradient(180deg, #f8fafc 0%, #eef2f7 100%);
}

.login-card {
  width: 100%;
  max-width: 420px;
  background: #ffffff;
  border: 1px solid var(--border-light);
  border-radius: 16px;
  box-shadow: 0 12px 32px -8px rgba(15, 23, 42, 0.08), 0 2px 6px rgba(15, 23, 42, 0.03);
  padding: 32px 30px;
}

.login-brand {
  display: flex;
  align-items: center;
  gap: 14px;
  margin-bottom: 24px;
}

.brand-icon {
  display: flex;
  align-items: center;
  justify-content: center;
  flex-shrink: 0;
}

.login-title {
  margin: 0;
  font-size: 21px;
  font-weight: 700;
  color: var(--text-primary);
}

.login-subtitle {
  margin: 3px 0 0;
  font-size: 13px;
  color: var(--text-muted);
}

.login-error-banner {
  display: flex;
  align-items: center;
  gap: 8px;
  padding: 10px 14px;
  margin-bottom: 18px;
  border-radius: 8px;
  background: var(--red-bg);
  border: 1px solid var(--red-border);
  color: var(--red-text);
  font-size: 13.5px;
  font-weight: 500;
}

.login-form {
  display: flex;
  flex-direction: column;
  gap: 18px;
}

.password-input-wrap {
  position: relative;
  display: flex;
  align-items: center;
}

.password-input-wrap .input {
  padding-right: 58px;
}

.pwd-toggle-btn {
  position: absolute;
  right: 10px;
  border: none;
  background: transparent;
  color: var(--text-muted);
  font-size: 12.5px;
  font-family: inherit;
  cursor: pointer;
  padding: 4px 6px;
}

.pwd-toggle-btn:hover {
  color: var(--primary);
}

.login-submit-btn {
  width: 100%;
  padding: 10px 18px;
  font-size: 15px;
  font-weight: 600;
  margin-top: 4px;
}

.login-role-guide {
  margin-top: 22px;
  padding-top: 16px;
  border-top: 1px solid var(--border-light);
  font-size: 12.5px;
  color: var(--text-muted);
}

.login-role-guide summary {
  cursor: pointer;
  user-select: none;
  font-weight: 500;
}

.guide-body {
  margin-top: 10px;
  display: flex;
  flex-direction: column;
  gap: 7px;
  padding: 10px 12px;
  background: var(--bg-subtle);
  border-radius: 8px;
}

.guide-row {
  display: flex;
  flex-direction: column;
  gap: 2px;
  color: var(--text-secondary);
}

.guide-row code {
  font-family: var(--font-mono);
  background: #ffffff;
  padding: 1px 5px;
  border-radius: 4px;
  border: 1px solid var(--border-light);
  color: var(--primary);
}
</style>
