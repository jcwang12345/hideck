<script setup lang="ts">
import { computed, onMounted, ref } from 'vue'
import { ElButton } from 'element-plus/es/components/button/index.mjs'
import { ElDialog } from 'element-plus/es/components/dialog/index.mjs'
import { ElInput } from 'element-plus/es/components/input/index.mjs'
import { ElMessage } from 'element-plus/es/components/message/index.mjs'
import { api, useAuthStore } from '../stores/auth'
import { useRoute, useRouter } from 'vue-router'
import { Person24Regular, LockClosed24Regular, ArrowRight24Regular } from '@vicons/fluent'
import LoginAppDownload from '../components/LoginAppDownload.vue'
import LoginTurnstile from '../components/LoginTurnstile.vue'
import { systemService } from '../services/system'
import { t } from '../i18n'
import { isChunkLoadLikeError } from '../utils/chunkLoadError'
import { postLoginDestination } from '../utils/loginNavigation'
import type { PasswordCredentialStatus } from '../types/credentials'

const auth = useAuthStore()
const router = useRouter()
const route = useRoute()
const form = ref({ username: '', password: '' })
const loading = ref(false)
const navigating = ref(false)
const navigationError = ref('')
const passwordChangeOpen = ref(false)
const changingPassword = ref(false)
const passwordChangeError = ref('')
const newPasswordInput = ref<{ focus: () => void } | null>(null)
const passwordChangeForm = ref({ old_password: '', new_password: '', confirm_password: '' })
const turnstileSiteKey = ref<string>()
const turnstileToken = ref('')
const turnstileWidget = ref<{ reset: () => void }>()
const loginConfigFailed = ref(false)
const canSignIn = computed(() => turnstileSiteKey.value !== undefined &&
  (!turnstileSiteKey.value || !!turnstileToken.value))

async function loadLoginConfig() {
  loginConfigFailed.value = false
  try {
    const { data } = await api.get<{ turnstile_site_key: string }>('/auth/login-config', { timeout: 8000 })
    if (typeof data.turnstile_site_key !== 'string') throw new Error('Invalid login configuration')
    turnstileSiteKey.value = data.turnstile_site_key
  } catch {
    loginConfigFailed.value = true
  }
}

onMounted(loadLoginConfig)

async function handleLogin() {
  if (loading.value || navigating.value || passwordChangeOpen.value) return
  if (auth.isAuthenticated && navigationError.value) {
    await completeLogin(t('login.welcome'))
    return
  }
  if (!form.value.username || !form.value.password) {
    ElMessage.warning(t('login.needCredentials'))
    return
  }
  if (!canSignIn.value) return

  navigationError.value = ''
  loading.value = true
  try {
    const result = await auth.login(form.value.username, form.value.password, turnstileToken.value)
    if (!result.ok) {
      turnstileWidget.value?.reset()
      const message = result.code === 'turnstile_unavailable'
        ? 'login.turnstileLoadFailed'
        : result.code === 'turnstile_invalid' || result.code === 'turnstile_required'
          ? 'login.turnstileTryAgain'
          : 'login.failed'
      ElMessage.error(t(message))
      return
    }
    if (await startPasswordRemediation(result.credential)) return
    await completeLogin(t('login.welcome'))
  } finally {
    loading.value = false
  }
}

async function startPasswordRemediation(status: PasswordCredentialStatus): Promise<boolean> {
  if (!status.change_required) return false
  if (status.management === 'environment') {
    const { ElMessageBox } = await import('element-plus/es/components/message-box/index.mjs')
    const variable = status.environment_variable || 'PROXY_WEB_PASSWORD'
    await ElMessageBox.alert(
      t('login.weakPasswordEnv', { variable }),
      t('login.weakPasswordTitle'),
      { confirmButtonText: t('login.weakPasswordAck'), showClose: false, closeOnClickModal: false, closeOnPressEscape: false, type: 'warning' }
    )
    return false
  }
  passwordChangeForm.value = {
    old_password: form.value.password,
    new_password: '',
    confirm_password: ''
  }
  form.value.password = ''
  passwordChangeError.value = ''
  passwordChangeOpen.value = true
  return true
}

async function submitPasswordChange() {
  passwordChangeError.value = validatePasswordChange()
  if (passwordChangeError.value) return

  changingPassword.value = true
  const result = await systemService.changePassword(passwordChangeForm.value)
  changingPassword.value = false
  if (!result.ok) {
    passwordChangeError.value = result.error.message || '密码更新失败'
    return
  }
  auth.applyToken(result.data.token)
  await completeLogin(t('login.passwordUpdated'))
}

function validatePasswordChange(): string {
  if (!passwordChangeForm.value.old_password || !passwordChangeForm.value.new_password) {
    return '请填写当前密码和新密码'
  }
  if (passwordChangeForm.value.new_password !== passwordChangeForm.value.confirm_password) {
    return '两次输入的新密码不一致'
  }
  return ''
}

async function completeLogin(message: string) {
  if (navigating.value) return
  navigating.value = true
  navigationError.value = ''
  passwordChangeOpen.value = false
  passwordChangeForm.value = { old_password: '', new_password: '', confirm_password: '' }
  passwordChangeError.value = ''
  form.value.password = ''

  let requested = typeof route.query.redirect === 'string' ? route.query.redirect : ''
  try {
    requested ||= sessionStorage.getItem('post_login_redirect') || ''
    sessionStorage.removeItem('post_login_redirect')
  } catch {
    // The route's redirect still works in browsers without session storage.
  }
  const destination = postLoginDestination(router, auth.user, requested)
  try {
    await router.replace(destination)
    if (auth.isAuthenticated && router.currentRoute.value.meta.requiresAuth) {
      ElMessage.success(message)
      return
    }
  } catch (error) {
    if (auth.isAuthenticated && isChunkLoadLikeError(error)) {
      // A stale or failed dynamic import stays rejected in the current
      // document. Enter the workspace with the existing session on reload.
      window.history.replaceState(window.history.state, '', router.resolve(destination).href)
      window.location.reload()
      return
    }
  } finally {
    navigating.value = false
  }
  navigationError.value = auth.isAuthenticated ? t('login.navigationFailed') : t('login.failed')
}
</script>

<template>
  <main class="login-page">
    <section class="login-identity" :aria-label="t('login.productAria')">
      <div class="network-map" aria-hidden="true">
        <span class="network-line line-a" />
        <span class="network-line line-b" />
        <span class="network-line line-c" />
        <span class="network-line line-d" />
        <span class="network-node node-a" />
        <span class="network-node node-b" />
        <span class="network-node node-c" />
        <span class="network-node node-d" />
        <span class="network-label label-a">CORE-01</span>
        <span class="network-label label-b">GW-02</span>
        <span class="network-label label-c">BTS-07</span>
      </div>

      <div class="identity-topline">
        <span class="identity-mark">S</span>
        <div>
          <strong>sky-card平台</strong>
          <span>MODEM CONTROL</span>
        </div>
      </div>

      <div class="identity-copy">
        <span class="identity-kicker">TELECOM OPERATIONS</span>
        <h1>{{ t('login.headline') }}</h1>
        <p>{{ t('login.lede') }}</p>
      </div>

      <div class="signal-panel" :aria-label="t('login.statusAria')">
        <div class="signal-bars" aria-hidden="true">
          <i /><i /><i /><i />
        </div>
        <div>
          <strong>CONTROL PLANE READY</strong>
          <span>QMI · MBIM · AT · IMS</span>
        </div>
        <span class="ready-dot" aria-hidden="true" />
      </div>
    </section>

    <section class="login-access">
      <div class="login-form-wrap">
        <header>
          <span class="form-kicker">SECURE ACCESS</span>
          <h2>{{ t('login.title') }}</h2>
          <p>{{ t('login.subtitle') }}</p>
        </header>

        <form @submit.prevent="handleLogin">
          <label for="login-username">{{ t('login.username') }}</label>
          <div class="field-shell">
            <Person24Regular aria-hidden="true" />
            <input
              id="login-username"
              v-model.trim="form.username"
              type="text"
              name="username"
              autocomplete="username"
              :placeholder="t('login.usernamePlaceholder')"
            />
          </div>

          <label for="login-password">{{ t('login.password') }}</label>
          <div class="field-shell">
            <LockClosed24Regular aria-hidden="true" />
            <input
              id="login-password"
              v-model="form.password"
              type="password"
              name="password"
              autocomplete="current-password"
              :placeholder="t('login.passwordPlaceholder')"
            />
          </div>

          <LoginTurnstile v-if="turnstileSiteKey" ref="turnstileWidget"
            v-model="turnstileToken" :site-key="turnstileSiteKey" />
          <div v-else-if="loginConfigFailed" class="login-config-error" role="alert">
            <span>{{ t('login.turnstileLoadFailed') }}</span>
            <button type="button" @click="loadLoginConfig">{{ t('login.turnstileRetry') }}</button>
          </div>
          <p v-if="navigationError" class="password-change-error" role="alert">{{ navigationError }}</p>
          <button type="submit" :disabled="loading || navigating || (!canSignIn && !(auth.isAuthenticated && navigationError))">
            <span v-if="loading || navigating" class="login-spinner" aria-hidden="true" />
            <span>{{ loading || navigating ? t('login.verifying') : auth.isAuthenticated && navigationError ? t('login.enterWorkspace') : t('login.submit') }}</span>
            <ArrowRight24Regular v-if="!loading && !navigating" aria-hidden="true" />
          </button>
        </form>

        <footer>sky-card平台 · 2026</footer>
      </div>
    </section>

    <LoginAppDownload />

    <el-dialog
      v-model="passwordChangeOpen"
      :title="t('login.changePassword')"
      width="min(440px, calc(100vw - 32px))"
      :show-close="false"
      :close-on-click-modal="false"
      :close-on-press-escape="false"
      @opened="newPasswordInput?.focus()"
    >
      <form class="password-change-form" @submit.prevent="submitPasswordChange">
        <p class="password-change-notice">当前密码仍是初始明文凭证或强度不足。建议立即修改。</p>

        <div class="space-y-1">
          <label for="login-current-password">当前密码</label>
          <el-input
            id="login-current-password"
            v-model="passwordChangeForm.old_password"
            type="password"
            show-password
            autocomplete="current-password"
          />
        </div>
        <div class="space-y-1">
          <label for="login-new-password">新密码</label>
          <el-input
            id="login-new-password"
            ref="newPasswordInput"
            v-model="passwordChangeForm.new_password"
            type="password"
            show-password
            autocomplete="new-password"
            placeholder="至少 8 位，建议 12 位以上"
          />
        </div>
        <div class="space-y-1">
          <label for="login-confirm-password">确认新密码</label>
          <el-input
            id="login-confirm-password"
            v-model="passwordChangeForm.confirm_password"
            type="password"
            show-password
            autocomplete="new-password"
          />
        </div>

        <p v-if="passwordChangeError" class="password-change-error" role="alert">
          {{ passwordChangeError }}
        </p>
        <div class="password-change-actions">
          <el-button native-type="button" :disabled="changingPassword" @click="completeLogin('欢迎回来')">
            稍后处理
          </el-button>
          <el-button type="primary" native-type="submit" :loading="changingPassword">
            更新密码并进入
          </el-button>
        </div>
      </form>
    </el-dialog>
  </main>
</template>

<style scoped>
.login-page {
  width: min(1024px, calc(100% - 40px));
  min-height: 620px;
  display: grid;
  grid-template-columns: minmax(0, 1.04fr) minmax(380px, .86fr);
  overflow: hidden;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-xl);
  background: var(--ui-surface);
  box-shadow: var(--ui-shadow-md);
}

.login-identity {
  position: relative;
  padding: 34px 38px;
  display: flex;
  flex-direction: column;
  justify-content: space-between;
  overflow: hidden;
  background:
    radial-gradient(circle at 76% 46%, color-mix(in srgb, var(--ui-accent) 8%, transparent), transparent 32%),
    var(--ui-bg);
  color: var(--ui-text);
}

.login-identity::before,
.login-identity::after {
  position: absolute;
  content: "";
  pointer-events: none;
}

.login-identity::before {
  inset: 0;
  opacity: .16;
  background-size: 54px 54px;
  background-image:
    linear-gradient(color-mix(in srgb, var(--ui-nav-muted) 20%, transparent) 1px, transparent 1px),
    linear-gradient(90deg, color-mix(in srgb, var(--ui-nav-muted) 20%, transparent) 1px, transparent 1px);
}

.login-identity::after {
  inset: 0;
  background: radial-gradient(circle at 70% 40%, color-mix(in srgb, var(--ui-accent) 8%, transparent), transparent 44%);
}

.network-map {
  position: absolute;
  inset: 0;
  z-index: 1;
  pointer-events: none;
}

.network-line {
  position: absolute;
  height: 1px;
  transform-origin: left center;
  background: color-mix(in srgb, var(--ui-accent) 42%, transparent);
}

.line-a { top: 18%; left: 8%; width: 44%; transform: rotate(9deg); }
.line-b { top: 36%; left: 46%; width: 42%; transform: rotate(-16deg); }
.line-c { top: 72%; left: 5%; width: 48%; transform: rotate(-7deg); }
.line-d { top: 60%; left: 63%; width: 34%; transform: rotate(21deg); }

.network-node {
  position: absolute;
  width: 7px;
  height: 7px;
  border: 1px solid var(--ui-accent);
  background: var(--ui-surface);
  box-shadow: 0 0 0 3px color-mix(in srgb, var(--ui-accent) 9%, transparent);
}

.node-a { top: 21%; left: 27%; }
.node-b { top: 30%; right: 17%; }
.node-c { bottom: 24%; left: 15%; }
.node-d { bottom: 15%; right: 9%; }

.network-label {
  position: absolute;
  color: color-mix(in srgb, var(--ui-accent) 66%, transparent);
  font: 9px/1 var(--ui-font-mono);
}

.label-a { top: 14%; left: 29%; }
.label-b { top: 26%; right: 9%; }
.label-c { bottom: 20%; left: 17%; }

.identity-topline,
.identity-copy,
.signal-panel {
  position: relative;
  z-index: 2;
}

.identity-topline {
  display: flex;
  align-items: center;
  gap: 12px;
}

.identity-mark {
  width: 36px;
  height: 36px;
  display: grid;
  place-items: center;
  border: 1px solid var(--ui-accent);
  border-radius: var(--ui-radius-md);
  background: var(--ui-accent);
  color: #fff;
  font-size: 17px;
  font-weight: 600;
}

.identity-topline div {
  display: flex;
  flex-direction: column;
}

.identity-topline strong {
  font-size: 17px;
  font-weight: 600;
  line-height: 1.1;
}

.identity-topline div span,
.identity-kicker,
.form-kicker {
  font-family: var(--ui-font-mono);
  letter-spacing: 0;
}

.identity-topline div span {
  margin-top: 3px;
  color: var(--ui-nav-muted);
  font-size: 12px;
}

.identity-copy {
  max-width: 430px;
}

.identity-kicker,
.form-kicker {
  color: var(--ui-accent);
  font-size: 12px;
  font-weight: 500;
  letter-spacing: .06em;
}

.identity-copy h1 {
  margin: 10px 0 12px;
  font-size: 40px;
  font-weight: 600;
  line-height: 1.15;
  letter-spacing: 0;
}

.identity-copy p {
  margin: 0;
  color: var(--ui-nav-muted);
  font-size: 15px;
}

.signal-panel {
  min-height: 64px;
  padding: 12px 14px;
  display: grid;
  grid-template-columns: 38px 1fr auto;
  align-items: center;
  gap: 12px;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-lg);
  background: var(--ui-surface);
}

.signal-bars {
  height: 28px;
  display: flex;
  align-items: flex-end;
  gap: 3px;
}

.signal-bars i {
  width: 5px;
  border-radius: 1px;
  background: var(--ui-accent);
}

.signal-bars i:nth-child(1) { height: 8px; }
.signal-bars i:nth-child(2) { height: 14px; }
.signal-bars i:nth-child(3) { height: 21px; }
.signal-bars i:nth-child(4) { height: 28px; }

.signal-panel div:nth-child(2) {
  display: flex;
  flex-direction: column;
  gap: 3px;
}

.signal-panel strong {
  font-family: var(--ui-font-mono);
  font-size: 12px;
}

.signal-panel div span {
  color: var(--ui-nav-muted);
  font-size: 12px;
}

.ready-dot {
  width: 8px;
  height: 8px;
  border-radius: 50%;
  background: var(--ui-success);
  box-shadow: 0 0 0 4px color-mix(in srgb, var(--ui-success) 12%, transparent);
}

.login-access {
  padding: 44px;
  display: grid;
  place-items: center;
  border-left: 1px solid var(--ui-border);
  background: var(--ui-surface);
}

.login-form-wrap {
  width: min(100%, 360px);
}

.login-form-wrap header {
  margin-bottom: 26px;
}

.login-form-wrap h2 {
  margin: 7px 0 5px;
  color: var(--ui-text);
  font-size: 24px;
  font-weight: 600;
  letter-spacing: 0;
}

.login-form-wrap header p {
  margin: 0;
  color: var(--ui-text-muted);
  font-size: 13px;
}

form {
  display: grid;
  gap: 9px;
}

label {
  margin-top: 7px;
  color: var(--ui-text);
  font-size: 13px;
  font-weight: 500;
}

.field-shell {
  height: 44px;
  padding: 0 13px;
  display: flex;
  align-items: center;
  gap: 10px;
  border: 1px solid var(--ui-border);
  border-radius: var(--ui-radius-input);
  background: var(--ui-surface);
  color: var(--ui-text-muted);
  transition: border-color 160ms ease, box-shadow 160ms ease;
}

.field-shell:focus-within {
  border-color: var(--ui-primary);
  box-shadow: var(--ui-focus);
}

.field-shell svg {
  width: 19px;
  height: 19px;
  flex: 0 0 19px;
}

input {
  width: 100%;
  min-width: 0;
  border: 0;
  outline: 0;
  background: transparent;
  color: var(--ui-text);
  font-size: 14px;
}

button {
  height: 44px;
  margin-top: 16px;
  display: flex;
  align-items: center;
  justify-content: center;
  gap: 9px;
  border: 0;
  border-radius: var(--ui-radius-md);
  background: var(--ui-primary-solid);
  color: #fff;
  font-weight: 600;
  cursor: pointer;
  transition: background-color 160ms ease;
}

button:hover:not(:disabled) { background: var(--ui-primary-hover); }
button:disabled { opacity: .58; cursor: not-allowed; }
button svg { width: 18px; height: 18px; }

.login-config-error { display: flex; align-items: baseline; flex-wrap: wrap; gap: 6px; color: var(--ui-text-muted); font-size: 13px; }
.login-config-error button, .login-config-error button:hover {
  height: auto;
  margin: 0;
  padding: 0;
  background: transparent;
  color: var(--ui-primary);
  text-decoration: underline;
}

.login-spinner {
  width: 18px;
  height: 18px;
  border: 2px solid rgba(255, 255, 255, .36);
  border-top-color: #fff;
  border-radius: 50%;
  animation: spin .7s linear infinite;
}

.login-form-wrap footer {
  margin-top: 26px;
  color: var(--ui-text-muted);
  font-family: var(--ui-font-mono);
  font-size: 12px;
  text-align: center;
}

.password-change-form {
  display: grid;
  gap: 14px;
}

.password-change-notice {
  margin: 0 0 2px;
  color: var(--ui-text-muted);
  font-size: 13px;
  line-height: 1.6;
}

.password-change-error {
  margin: 0;
  color: var(--ui-danger);
  font-size: 13px;
  line-height: 1.5;
}

.password-change-actions {
  display: grid;
  grid-template-columns: minmax(0, 1fr) minmax(0, 1.4fr);
  gap: 10px;
  margin-top: 4px;
}

.password-change-actions :deep(.el-button) {
  width: 100%;
  height: 44px;
  margin: 0;
  border-radius: var(--ui-radius-md);
}

.password-change-actions :deep(.el-button:not(.el-button--primary)) {
  border: 1px solid var(--ui-border);
  background: var(--ui-surface);
  color: var(--ui-text);
}

@keyframes spin { to { transform: rotate(360deg); } }

@media (max-width: 800px) {
  .login-page {
    width: min(520px, 100%);
    min-height: 0;
    grid-template-columns: 1fr;
  }

  .login-identity {
    min-height: 196px;
    padding: 22px;
  }

  .identity-copy h1 { font-size: 28px; }
  .identity-copy p { display: none; }
  .signal-panel { display: none; }
  .login-access {
    padding: 30px 24px;
    border-top: 1px solid var(--ui-border);
    border-left: 0;
  }
}

@media (max-width: 480px) {
  .login-identity {
    min-height: 174px;
    padding: 18px;
  }

  .identity-copy h1 {
    margin-bottom: 0;
    font-size: 26px;
  }

  .login-access {
    padding: 24px 18px;
  }

  .login-form-wrap header {
    margin-bottom: 20px;
  }

  .password-change-actions {
    grid-template-columns: minmax(0, 1fr);
  }
}

@media (max-height: 720px) and (min-width: 801px) {
  .login-page {
    min-height: 560px;
  }
}
</style>
