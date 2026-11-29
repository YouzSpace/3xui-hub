<script setup>
/**
 * 单条入站的分享（对齐 FLYX 的 share.tsx）。
 *
 * 展示客户端连接该入站所需的参数：连接地址、端口、SNI、Reality 公钥/短 ID、
 * 传输参数，以及二维码（内容是下面那行连接摘要，供手机对照参数，不是导入链接）。
 *
 * 重要：这里**不会**生成带用户凭据的分享链接（uuid / 密码属于具体用户，
 * 由订阅接口按 token 下发）。后端目前没有「单入站 → 链接」的只读接口，
 * 所以弹窗把「连接参数」直接给出，并把「面向最终用户的完整订阅地址入口」
 * 指到「用户」页；参数本身不暴露任何用户身份。
 */
import { computed, ref, watch, nextTick } from 'vue'
import QRCode from 'qrcode'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Modal from '@/components/ui/Modal.vue'
import { useToast } from '@/components/ui/Toast.vue'
import { shareInfoOf, shareJsonSnippet, shareSummary } from '@/composables/inboundShare'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  inbound: { type: Object, default: null },
  node: { type: Object, default: null },
})

const emit = defineEmits(['update:modelValue'])

const toast = useToast()
const open = computed({
  get: () => props.modelValue,
  set: (v) => emit('update:modelValue', v),
})

const info = computed(() => shareInfoOf(props.inbound, props.node))
const summary = computed(() => shareSummary(info.value))
const jsonSnippet = computed(() => shareJsonSnippet(info.value))

/** 二维码文本：可读的连接摘要（不是导入链接，客户端不会直接吃，用来核对参数）。 */
const qrText = computed(() => (info.value?.supported ? summary.value : ''))

const canvas = ref(null)

const renderQR = async () => {
  if (!canvas.value || !qrText.value) return
  try {
    await QRCode.toCanvas(canvas.value, qrText.value, {
      width: 180,
      margin: 2,
      color: { dark: '#111111', light: '#ffffff' },
    })
  } catch {
    /* 生成失败留白，参数仍可读 */
  }
}

watch(
  () => [props.modelValue, qrText.value],
  async ([visible]) => {
    if (!visible) return
    await nextTick()
    await renderQR()
  },
)

const copy = async (text) => {
  if (!text) return
  try {
    if (navigator.clipboard && window.isSecureContext) {
      await navigator.clipboard.writeText(text)
    } else {
      const ta = document.createElement('textarea')
      ta.value = text
      document.body.appendChild(ta)
      ta.select()
      document.execCommand('copy')
      document.body.removeChild(ta)
    }
    toast.success('已复制')
  } catch {
    toast.error('复制失败')
  }
}

const rows = computed(() => {
  const i = info.value
  if (!i) return []
  const out = [
    ['连接地址', i.host || '—'],
    ['端口', String(i.port || '—')],
    ['协议', i.protocol ? i.protocol.toUpperCase() : '—'],
    ['传输', i.network || '—'],
    ['安全层', i.security || 'none'],
  ]
  if (i.serverName) out.push(['SNI / 服务名', i.serverName])
  if (i.security === 'reality') {
    out.push(['Reality 公钥', i.reality.publicKey || '（未生成）'])
    out.push(['Reality 短 ID', i.reality.shortId || '（未设置）'])
    out.push(['客户端指纹', i.reality.fingerprint || 'chrome'])
  }
  for (const [k, v] of Object.entries(i.transport || {})) {
    if (v) out.push([`传输 · ${k}`, String(v)])
  }
  if (i.protocol === 'shadowsocks') out.push(['加密方式', i.ssMethod || '—'])
  return out
})
</script>

<template>
<Modal v-model="open" :title="`分享 · ${inbound?.tag || ''}`" width="600px">
  <div class="ibm-panel">
    <p class="an-hint">
      下面是客户端连接这条入站需要的服务端参数<strong>（不含用户凭据）</strong>。
      发给用户导入的完整订阅请到「用户」页复制订阅地址 —— 链接里的 uuid / 密码属于具体用户。
    </p>

    <p v-if="info && info.reason" class="an-hop-error">{{ info.reason }}</p>
    <p v-else-if="!inbound" class="an-hop-dim">加载中…</p>

    <template v-if="info && info.supported && info.host">
      <div class="ibs-share">
        <div class="ibs-share-params">
          <div v-for="[label, value] in rows" :key="label" class="ibs-row">
            <span class="ibs-label">{{ label }}</span>
            <span class="ibs-value mono">{{ value }}</span>
          </div>
          <div class="ibs-actions">
            <Button size="sm" variant="secondary" @click="copy(summary)">
              <Icon name="copy" :size="14" /> 复制连接摘要
            </Button>
            <Button v-if="jsonSnippet" size="sm" variant="secondary" @click="copy(jsonSnippet)">
              <Icon name="copy" :size="14" /> 复制 JSON
            </Button>
          </div>
        </div>
        <div class="ibs-share-qr">
          <canvas ref="canvas" class="ibs-qr-canvas"></canvas>
          <p class="an-hop-dim">扫码得到连接摘要（核对参数用）</p>
        </div>
      </div>

      <details v-if="jsonSnippet" class="ibs-json">
        <summary>连接参数 JSON（供人工核对，不含用户凭据）</summary>
        <pre class="ibs-json-text">{{ jsonSnippet }}</pre>
      </details>

      <p class="an-hint">
        该入站归属服务器：<strong>{{ inbound?.__nodeName || node?.name || '—' }}</strong>
        <template v-if="inbound?.enabled === false"> · 当前已停用</template>
      </p>
    </template>
  </div>

  <template #footer>
    <Button variant="ghost" @click="open = false">关闭</Button>
  </template>
</Modal>
</template>

<style scoped src="@/assets/styles/pages/admin/Inbounds.css"></style>
