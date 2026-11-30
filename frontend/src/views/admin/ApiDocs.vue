<script setup>
/**
 * 接口文档：给对接方直接照着抄的。
 *
 * 内容来自后端 Platform.Docs()，加新平台文档自动出现，不用改这里。
 */
import { onMounted, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Badge from '@/components/ui/Badge.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const props = defineProps({
  platform: { type: Object, required: true },
})

const toast = useToast()
const docs = ref([])
const loading = ref(false)

onMounted(async () => {
  loading.value = true
  try {
    const data = await adminApi.apiDocs(props.platform.key)
    const first = Array.isArray(data) ? data[0] : null
    docs.value = first?.docs || []
  } catch (e) {
    toast.error(e.message || '加载失败')
  } finally {
    loading.value = false
  }
})

// 通用的认证说明（两个平台差别很大，各写一段）
const authNotes = {
  open: {
    title: '认证方式：Bearer Token',
    lines: [
      '每个请求带一个 header：Authorization: Bearer <你的 API Key>',
      'Key 和 Secret 在「对接方」里创建时给一次，Secret 之后可重置但不再显示。',
      '响应统一 {"ok":true,"data":...} / {"ok":false,"error_code":"...","error_message":"..."}',
    ],
  },
  dujiao: {
    title: '认证方式：HMAC-SHA256 签名',
    lines: [
      '三个 header：Dujiao-Next-Api-Key / Dujiao-Next-Timestamp / Dujiao-Next-Signature',
      '签名串 = "{method}\\n{path}\\n{timestamp}\\n{md5(body)}"，用 Secret 做 HMAC-SHA256 后 hex',
      'path 只取路径部分，不带 query；时间戳允许 ±60 秒误差',
      '同一个签名 60 秒内只能用一次（重放会被拒）',
    ],
  },
}
</script>

<template>
  <div class="apid">
    <Card v-if="authNotes[platform.key]" class="apid-auth">
      <h3 class="apid-auth-title">{{ authNotes[platform.key].title }}</h3>
      <ul class="apid-auth-list">
        <li v-for="(l, i) in authNotes[platform.key].lines" :key="i">{{ l }}</li>
      </ul>
      <p class="apid-hint">
        金额一律以「分」为单位的整数返回（独角兽协议里是 decimal 字符串，按它协议来）。
      </p>
    </Card>

    <div v-if="loading" class="apid-loading">加载中…</div>

    <Card v-for="(ep, i) in docs" :key="i" class="apid-ep" :padding="false">
      <div class="apid-ep-head">
        <Badge :variant="ep.method === 'GET' ? 'info' : 'success'">{{ ep.method }}</Badge>
        <code class="apid-path">{{ ep.path }}</code>
      </div>
      <p class="apid-summary">{{ ep.summary }}</p>

      <div v-if="ep.request" class="apid-block">
        <span class="apid-label">请求</span>
        <pre class="apid-pre">{{ ep.request }}</pre>
      </div>
      <div v-if="ep.response" class="apid-block">
        <span class="apid-label">响应</span>
        <pre class="apid-pre">{{ ep.response }}</pre>
      </div>
      <p v-if="ep.note" class="apid-note">注意：{{ ep.note }}</p>
    </Card>

    <div v-if="!loading && !docs.length" class="apid-loading">这个平台还没有文档</div>
  </div>
</template>

<style scoped>
.apid {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.apid-auth-title {
  margin: 0 0 var(--space-2);
  font-size: var(--text-sm);
  color: var(--text-primary);
}
.apid-auth-list {
  margin: 0;
  padding-left: 18px;
  font-size: var(--text-xs);
  color: var(--text-secondary);
  line-height: 1.9;
}
.apid-hint {
  margin: var(--space-2) 0 0;
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.apid-loading {
  padding: var(--space-5);
  text-align: center;
  color: var(--text-muted);
  font-size: var(--text-sm);
}
.apid-ep {
  padding: var(--space-3);
}
.apid-ep-head {
  display: flex;
  align-items: center;
  gap: var(--space-2);
  margin-bottom: 6px;
}
.apid-path {
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs);
  color: var(--text-primary);
  word-break: break-all;
}
.apid-summary {
  margin: 0 0 var(--space-2);
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apid-block {
  margin-top: var(--space-2);
}
.apid-label {
  display: block;
  margin-bottom: 4px;
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.apid-pre {
  margin: 0;
  padding: var(--space-2);
  border-radius: var(--radius-md);
  background: var(--bg-elevated);
  font-family: var(--font-mono, monospace);
  font-size: 11px;
  line-height: 1.7;
  overflow-x: auto;
  white-space: pre-wrap;
  word-break: break-all;
}
.apid-note {
  margin: var(--space-2) 0 0;
  font-size: var(--text-xs);
  color: var(--text-muted);
  line-height: 1.7;
}
</style>
