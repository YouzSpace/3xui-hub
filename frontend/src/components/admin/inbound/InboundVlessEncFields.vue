<script setup>
/**
 * VLESS Encryption（仅 VLESS）：3x-ui 同款 decryption / encryption 密钥对。
 *
 * 设计语言：Linear 式暖黑/近黑面板、发丝线分层、充足留白与单一靛紫强调。
 * 信息只分三块：标题状态 → 算法/操作条 → 等宽密钥字段 + 说明。
 */
import { computed, ref, watch } from 'vue'
import Button from '@/components/ui/Button.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import Icon from '@/components/ui/Icon.vue'
import Select from '@/components/ui/Select.vue'
import {
  VLESS_ENC_OPTIONS,
  detectVlessEncAuthKind,
  isVlessEncEnabled,
  normalizeVlessEncValue,
} from '@/composables/vlessEncryption'
import { useInboundCtx } from './formContext'

const {
  form,
  modalOpen,
  nodeId,
  clientTargets,
  generatingVlessEnc,
  generateVlessEncryption,
  clearVlessEncryption,
} = useInboundCtx()

const isVless = computed(() => form.value.protocol === 'vless')
const enabled = computed(() =>
  isVlessEncEnabled(form.value.vless_decryption, form.value.vless_encryption),
)

const selectedKind = ref('x25519')
const selectedLabel = computed(
  () => VLESS_ENC_OPTIONS.find((o) => o.value === selectedKind.value)?.label || VLESS_ENC_OPTIONS[0].label,
)

watch(
  () => [modalOpen.value, form.value.vless_decryption, form.value.vless_encryption],
  ([open]) => {
    if (!open) return
    const clientValue =
      normalizeVlessEncValue(form.value.vless_encryption) !== 'none'
        ? form.value.vless_encryption
        : form.value.vless_decryption
    selectedKind.value = detectVlessEncAuthKind(clientValue)
  },
  { immediate: true },
)

const hasValue = (value) => normalizeVlessEncValue(value) !== 'none'

const singboxWarning = computed(() => {
  if (!enabled.value) return ''
  const targets = Array.isArray(clientTargets.value) ? clientTargets.value : []
  const sendsSingbox = targets.length === 0 || targets.includes('singbox')
  return sendsSingbox
    ? 'sing-box 暂不支持 VLESS Encryption；公共组或包含 sing-box 时，该节点不会下发给 sing-box。'
    : ''
})

const onGenerate = () => {
  if (!nodeId.value) return
  generateVlessEncryption(selectedKind.value)
}
</script>

<template>
  <section v-if="isVless" class="ve" :class="{ 've--on': enabled }">
    <header class="ve-head">
      <div class="ve-head-main">
        <span class="ve-eyebrow">VLESS ENCRYPTION</span>
        <h3 class="ve-title">传输加密</h3>
      </div>
      <span class="ve-status" :class="{ 've-status--on': enabled }">
        <span class="ve-status-dot" aria-hidden="true"></span>
        {{ enabled ? '已启用' : '未启用' }}
      </span>
    </header>

    <div class="ve-bar">
      <div class="ve-picker">
        <span class="ve-picker-label">选择算法</span>
        <Select v-model="selectedKind" :options="VLESS_ENC_OPTIONS" size="sm" />
      </div>
      <div class="ve-actions">
        <Button
          class="ve-generate"
          size="sm"
          variant="secondary"
          :loading="generatingVlessEnc"
          :disabled="!nodeId"
          @click="onGenerate"
        >
          <Icon v-if="!generatingVlessEnc" name="key" :size="14" />
          生成密钥
        </Button>
        <Button size="sm" variant="ghost" :disabled="!enabled" @click="clearVlessEncryption">
          清除
        </Button>
      </div>
    </div>
    <p class="ve-selected">
      <span class="ve-selected-mark" aria-hidden="true"></span>
      当前选择：{{ selectedLabel }}
    </p>

    <div class="ve-fields">
      <div class="ve-field">
        <div class="ve-field-head">
          <div class="ve-field-title-wrap">
            <span class="ve-field-title">解密</span>
            <span class="ve-field-role">服务端</span>
          </div>
          <CopyButton v-if="hasValue(form.vless_decryption)" :text="form.vless_decryption" label="复制" />
        </div>
        <textarea
          v-model="form.vless_decryption"
          class="ve-code"
          rows="2"
          spellcheck="false"
          autocomplete="off"
          aria-label="VLESS Encryption 服务端解密密钥"
          placeholder="none"
        />
      </div>

      <div class="ve-field">
        <div class="ve-field-head">
          <div class="ve-field-title-wrap">
            <span class="ve-field-title">加密</span>
            <span class="ve-field-role">客户端 / 订阅链接</span>
          </div>
          <CopyButton v-if="hasValue(form.vless_encryption)" :text="form.vless_encryption" label="复制" />
        </div>
        <textarea
          v-model="form.vless_encryption"
          class="ve-code ve-code--client"
          rows="3"
          spellcheck="false"
          autocomplete="off"
          aria-label="VLESS Encryption 客户端加密密钥"
          placeholder="none"
        />
      </div>
    </div>

    <div class="ve-notes">
      <p>与节点内核 <code>xray vlessenc</code> 同格式生成；解密值只留在服务端，加密值进入订阅与出站链接。</p>
      <p>修改后已有订阅链接需要重新拉取；节点与客户端内核均需支持 VLESS Encryption。</p>
      <p v-if="singboxWarning" class="ve-warn">{{ singboxWarning }}</p>
    </div>
  </section>
</template>

<style scoped>
.ve {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
  margin: var(--space-1) 0;
  padding: var(--space-4);
  border: 1px solid var(--ve-border);
  border-radius: var(--radius-xl);
  background: var(--ve-bg);
  color: var(--ve-text);
  box-shadow: var(--shadow-sm);
}

.ve-head {
  display: flex;
  align-items: flex-start;
  justify-content: space-between;
  gap: var(--space-3);
}

.ve-head-main {
  display: flex;
  flex-direction: column;
  gap: 2px;
  min-width: 0;
}

.ve-eyebrow {
  color: var(--ve-accent);
  font-size: 10px;
  font-weight: var(--font-semibold);
  letter-spacing: 0.12em;
  line-height: 1.4;
}

.ve-title {
  margin: 0;
  color: var(--ve-text);
  font-size: var(--text-md);
  font-weight: var(--font-medium);
  line-height: 1.35;
}

.ve-status {
  display: inline-flex;
  align-items: center;
  gap: 6px;
  flex: none;
  padding: 3px 9px;
  border: 1px solid var(--ve-border);
  border-radius: var(--radius-full);
  background: transparent;
  color: var(--ve-muted);
  font-size: var(--text-xs);
  line-height: 1.4;
}

.ve-status--on {
  border-color: var(--ve-accent-soft);
  background: var(--ve-accent-soft);
  color: var(--ve-accent);
}

.ve-status-dot {
  width: 6px;
  height: 6px;
  border-radius: var(--radius-full);
  background: var(--ve-muted);
}

.ve-status--on .ve-status-dot {
  background: var(--ve-accent);
  box-shadow: 0 0 0 2px var(--ve-accent-soft);
}

.ve-bar {
  display: grid;
  grid-template-columns: minmax(0, 1fr) auto;
  align-items: end;
  gap: var(--space-2);
  padding: var(--space-3);
  border: 1px solid var(--ve-border);
  border-radius: var(--radius-lg);
  background: var(--ve-surface);
}

.ve-picker {
  display: flex;
  flex-direction: column;
  gap: 4px;
  min-width: 0;
}

.ve-picker-label {
  color: var(--ve-muted);
  font-size: 11px;
  line-height: 1.3;
}

.ve-actions {
  display: flex;
  align-items: center;
  gap: 4px;
}

.ve-generate {
  border-color: var(--ve-accent) !important;
  background: var(--ve-accent) !important;
  color: var(--ve-on-accent) !important;
}

.ve-generate:hover:not(:disabled) {
  border-color: var(--ve-accent-hover) !important;
  background: var(--ve-accent-hover) !important;
}

.ve-selected {
  display: flex;
  align-items: center;
  gap: 6px;
  margin: -4px 0 0;
  color: var(--ve-muted);
  font-size: 11px;
  line-height: 1.5;
}

.ve-selected-mark {
  width: 4px;
  height: 4px;
  border-radius: var(--radius-full);
  background: var(--ve-accent);
}

.ve-fields {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}

.ve-field {
  display: flex;
  flex-direction: column;
  gap: 6px;
  min-width: 0;
}

.ve-field-head {
  display: flex;
  align-items: center;
  justify-content: space-between;
  gap: var(--space-2);
  min-height: 22px;
}

.ve-field-title-wrap {
  display: flex;
  align-items: center;
  gap: 8px;
  min-width: 0;
}

.ve-field-title {
  color: var(--ve-text);
  font-size: var(--text-xs);
  font-weight: var(--font-medium);
  line-height: 1.4;
}

.ve-field-role {
  color: var(--ve-muted);
  font-size: 10px;
  letter-spacing: 0.03em;
  line-height: 1.4;
}

.ve-field-head :deep(.copy-btn) {
  display: inline-flex;
  align-items: center;
  gap: 4px;
  padding: 2px 6px;
  border: 0;
  border-radius: var(--radius-sm);
  background: transparent;
  color: var(--ve-muted);
  font-size: 11px;
  line-height: 1.4;
}

.ve-field-head :deep(.copy-btn:hover) {
  background: var(--ve-accent-soft);
  color: var(--ve-accent);
}

.ve-code {
  display: block;
  width: 100%;
  min-height: 58px;
  max-height: 108px;
  padding: 10px 12px;
  border: 1px solid var(--ve-border);
  border-radius: var(--radius-lg);
  background: var(--ve-code-bg);
  color: var(--ve-text);
  font-family: var(--font-mono);
  font-size: 11px;
  line-height: 1.55;
  letter-spacing: -0.01em;
  overflow: auto;
  resize: vertical;
  word-break: break-all;
  overflow-wrap: anywhere;
  transition: border-color var(--duration-fast) var(--ease-out),
    box-shadow var(--duration-fast) var(--ease-out);
}

.ve-code--client {
  min-height: 72px;
}

.ve-code::placeholder {
  color: var(--ve-muted);
  opacity: 0.6;
}

.ve-code:focus {
  outline: none;
  border-color: var(--ve-accent);
  box-shadow: 0 0 0 3px var(--ve-accent-soft);
}

.ve-notes {
  display: flex;
  flex-direction: column;
  gap: 4px;
  padding-top: var(--space-3);
  border-top: 1px solid var(--ve-border);
}

.ve-notes p {
  margin: 0;
  color: var(--ve-muted);
  font-size: 11px;
  line-height: 1.65;
}

.ve-notes code {
  padding: 1px 4px;
  border-radius: var(--radius-sm);
  background: var(--ve-accent-soft);
  color: var(--ve-text);
  font-family: var(--font-mono);
  font-size: 10px;
}

.ve-notes .ve-warn {
  color: var(--warning);
}

@media (max-width: 560px) {
  .ve {
    padding: var(--space-3);
  }

  .ve-bar {
    grid-template-columns: 1fr;
    align-items: stretch;
  }

  .ve-actions {
    justify-content: flex-end;
  }
}
</style>
