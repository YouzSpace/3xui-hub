<script setup>
/**
 * API 渠道订单：只看通过 API 下的单（面板自营的不在这里）。
 */
import { onMounted, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Badge from '@/components/ui/Badge.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

defineProps({
  platform: { type: Object, required: true },
})

const toast = useToast()
const list = ref([])
const loading = ref(false)

function yuan(cents) {
  return (Number(cents || 0) / 100).toFixed(2)
}

function fmt(t) {
  return String(t || '').replace('T', ' ').slice(0, 16)
}

function statusVariant(s) {
  const v = String(s || '').toLowerCase()
  if (v === 'paid' || v === 'delivered' || v === 'completed') return 'success'
  if (v === 'failed' || v === 'cancelled') return 'danger'
  return 'default'
}

onMounted(async () => {
  loading.value = true
  try {
    const data = await adminApi.apiOrders(0)
    list.value = Array.isArray(data) ? data : []
  } catch (e) {
    toast.error(e.message || '加载失败')
  } finally {
    loading.value = false
  }
})
</script>

<template>
  <div class="apio">
    <div class="apio-head">
      <span class="apio-count">{{ list.length }} 笔订单<span v-if="loading"> · 加载中…</span></span>
    </div>

    <Card :padding="false">
      <div v-if="!list.length && !loading" class="apio-empty">还没有通过 API 下的单</div>
      <table v-else class="apio-table">
        <thead>
          <tr>
            <th>订单号</th>
            <th>对方的单号</th>
            <th>套餐</th>
            <th class="ta-r">金额</th>
            <th>买家邮箱</th>
            <th>状态</th>
            <th>时间</th>
          </tr>
        </thead>
        <tbody>
          <tr v-for="row in list" :key="row.id">
            <td class="apio-mono">{{ row.order_no }}</td>
            <td class="apio-mono apio-sub">{{ row.api_order_no || '—' }}</td>
            <td>{{ row.plan_name || '—' }}</td>
            <td class="ta-r apio-money">¥{{ yuan(row.amount) }}</td>
            <td class="apio-sub">{{ row.email || '—' }}</td>
            <td>
              <Badge :variant="statusVariant(row.status)">{{ row.status }}</Badge>
            </td>
            <td class="apio-sub">{{ fmt(row.created_at) }}</td>
          </tr>
        </tbody>
      </table>
    </Card>
  </div>
</template>

<style scoped>
.apio {
  display: flex;
  flex-direction: column;
  gap: var(--space-3);
}
.apio-head {
  display: flex;
  justify-content: space-between;
  align-items: center;
}
.apio-count {
  font-size: var(--text-sm);
  color: var(--text-secondary);
}
.apio-empty {
  padding: var(--space-6);
  text-align: center;
  color: var(--text-muted);
  font-size: var(--text-sm);
}
.apio-table {
  width: 100%;
  border-collapse: collapse;
  font-size: var(--text-sm);
}
.apio-table th {
  padding: 10px 12px;
  text-align: left;
  font-weight: 500;
  color: var(--text-muted);
  border-bottom: 1px solid var(--border-subtle);
  white-space: nowrap;
}
.apio-table td {
  padding: 10px 12px;
  border-bottom: 1px solid var(--border-subtle);
  color: var(--text-primary);
}
.ta-r {
  text-align: right;
}
.apio-mono {
  font-family: var(--font-mono, monospace);
  font-size: var(--text-xs);
}
.apio-sub {
  font-size: var(--text-xs);
  color: var(--text-muted);
}
.apio-money {
  font-variant-numeric: tabular-nums;
}
@media (max-width: 767px) {
  .apio-table th:nth-child(2),
  .apio-table td:nth-child(2),
  .apio-table th:nth-child(7),
  .apio-table td:nth-child(7) {
    display: none;
  }
}
</style>
