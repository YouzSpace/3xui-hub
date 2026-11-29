<script setup>
/**
 * 客户端兼容矩阵（issue #152）：一行一个客户端，协议 / 传输 / 安全各一组 chip。
 *
 * 只读展示 —— 这张表是内核能力事实，不是「想改就能改」的策略开关；
 * 改它等于骗管理员配出连不上的节点，所以不给编辑，只给看清。
 *
 * 能力表来自 composables/clientMatrix（后端 clientmatrix 的镜像，有防分叉测试锁）。
 */
import { computed } from 'vue'
import { CLIENT_CAPABILITIES, CLIENT_OPTIONS, FORMAT_CLIENT, MLKEM_MIN_VERSION } from '@/composables/clientMatrix'

/**
 * missing 是该客户端相对「三家并集」缺的传输 —— 现在只有 sing-box 的 xhttp，
 * 但按差集算而不是写死，将来任何一行变窄都会自动显示出来。
 */
const rows = computed(() => {
  const allTransports = ['tcp', 'ws', 'grpc', 'httpupgrade', 'xhttp']
  return CLIENT_OPTIONS.map((opt) => {
    const cap = CLIENT_CAPABILITIES[opt.value] || { protocols: [], transports: [], securities: [] }
    const format = Object.entries(FORMAT_CLIENT).find(([, c]) => c === opt.value)?.[0] || '—'
    return {
      client: opt.value,
      label: opt.label,
      format: format === 'base64' ? 'base64（默认）' : format,
      protocols: cap.protocols,
      transports: cap.transports,
      securities: cap.securities || [],
      // 安全层的差异只有一条且与版本相关：sing-box 连不上 ≥26.9.8 的 REALITY。
      securityNote: opt.value === 'singbox' ? `reality 需内核 < ${MLKEM_MIN_VERSION}` : '',
      missing: allTransports.filter((t) => !cap.transports.includes(t)),
    }
  })
})
</script>

<template>
  <div class="sub-settings-section">
    <h3 class="sub-settings-section-title">客户端兼容</h3>
    <p class="sub-settings-section-desc">
      每种客户端能吃哪些协议与传输。入站表单里选了下发客户端后，协议/传输下拉只保留这里的交集。
    </p>

    <div class="sub-compat">
      <div v-for="row in rows" :key="row.client" class="sub-compat-row">
        <div class="sub-compat-head">
          <span class="sub-compat-name">{{ row.label }}</span>
          <span class="sub-compat-sub">订阅格式：{{ row.format }}</span>
        </div>
        <div class="sub-compat-line">
          <span class="sub-compat-key">协议</span>
          <span class="sub-compat-chips">
            <span v-for="p in row.protocols" :key="p" class="sub-compat-chip">{{ p }}</span>
          </span>
        </div>
        <div class="sub-compat-line">
          <span class="sub-compat-key">传输</span>
          <span class="sub-compat-chips">
            <span v-for="t in row.transports" :key="t" class="sub-compat-chip">{{ t }}</span>
            <span v-if="row.missing.length" class="sub-compat-chip sub-compat-chip--off">
              {{ row.missing.join(' / ') }} 不支持
            </span>
          </span>
        </div>
        <div class="sub-compat-line">
          <span class="sub-compat-key">安全</span>
          <span class="sub-compat-chips">
            <span v-for="s in row.securities" :key="s" class="sub-compat-chip">{{ s }}</span>
            <span v-if="row.securityNote" class="sub-compat-chip sub-compat-chip--warn">
              {{ row.securityNote }}
            </span>
          </span>
        </div>
      </div>
    </div>
    <p class="sub-settings-field-hint">
      注：sing-box 内核没有 xhttp 传输（升级也不会支持），这是内核能力边界而非配置问题。
      公共组（不指定客户端）的入站只能用三家都支持的组合。
    </p>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/SubscriptionSettings.css"></style>
