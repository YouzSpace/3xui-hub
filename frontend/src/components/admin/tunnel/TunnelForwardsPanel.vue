<script setup>
/**
 * 线路展开区：该线路下的转发规则（只读）。
 *
 * 隧道页只管「线路」，规则的增删改在转发页完成 —— 所以这里只展示
 * 落地地址 / 入口端口 / 策略 / 状态，并给一个跳到转发页的入口，
 * 避免用户在两处都能编辑同一份数据。
 */
import { ref, watch, onActivated, onUnmounted } from 'vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'

const props = defineProps({
  tunnelId: { type: [Number, String], required: true },
})

const rules = ref([])
const loading = ref(false)
const error = ref('')
// 切线路 / 页面卸载时取消上一个请求，迟到的响应不能写进新线路的展开区。
let controller = null

const load = async () => {
  controller?.abort()
  controller = new AbortController()
  const signal = controller.signal
  loading.value = true
  error.value = ''
  try {
    const res = await adminApi.listForwards({ tunnel_id: props.tunnelId }, { signal })
    if (signal.aborted) return
    rules.value = Array.isArray(res) ? res : []
  } catch (e) {
    if (signal.aborted) return
    error.value = e?.message || '加载规则失败'
    rules.value = []
  } finally {
    if (!signal.aborted) loading.value = false
  }
}

watch(() => props.tunnelId, load, { immediate: true })

// 布局是 keep-alive：从转发页改完规则切回隧道页，展开区跟着重拉一次。
// 首次激活与挂载同时发生（watch immediate 已拉过），跳过以免首屏连发两次。
let activatedOnce = false
onActivated(() => {
  if (activatedOnce) load()
  activatedOnce = true
})

onUnmounted(() => controller?.abort())

/**
 * 入口端口：「监听地址:端口」，没填监听 IP 时用「#节点id:端口」。
 * 后端当前把节点名放在与 ports 同序的 node_names 里（值是入口 in_ip），
 * 所以这里优先 in_ip、其次同序 node_names、最后退回节点 id —— 拿不到就直说。
 */
const portsText = (r) => {
  const ports = Array.isArray(r.ports) ? r.ports : []
  if (!ports.length) return ''
  const names = Array.isArray(r.node_names) ? r.node_names : []
  return ports
    .map((p, i) => {
      const host = (p.in_ip || '').trim() || (names[i] || '').trim() || `#${p.node_id}`
      return `${host}:${p.port}`
    })
    .join('、')
}

const strategyLabel = (v) => (v === 'round' ? '轮询' : '主备')
</script>

<template>
  <div class="tn-rules">
    <div class="tn-rules-head">
      <span class="tn-rules-title">该线路下的转发规则</span>
      <router-link to="/admin/forward" class="tn-link">
        去「转发」页管理规则
        <Icon name="chevron-right" :size="14" />
      </router-link>
    </div>

    <div v-if="loading" class="tn-rules-state">加载中…</div>
    <div v-else-if="error" class="tn-rules-state tn-rules-state--err">
      {{ error }}
      <Button variant="secondary" size="sm" @click="load">重试</Button>
    </div>
    <p v-else-if="!rules.length" class="tn-rules-state">
      还没有转发规则。规则在「转发」页新建，挂到本线路后即可指定落地地址和入口端口。
    </p>
    <table v-else class="ch-table tn-rules-table">
      <thead>
        <tr>
          <th>规则名称</th>
          <th>落地地址</th>
          <th>入口端口</th>
          <th>策略</th>
          <th>状态</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="r in rules" :key="r.id">
          <td>{{ r.name }}</td>
          <td class="mono">{{ r.remote_addr || '—' }}</td>
          <td class="mono">{{ portsText(r) || '未配置入口' }}</td>
          <td>{{ strategyLabel(r.strategy) }}</td>
          <td>
            <Badge :variant="r.status === 1 ? 'success' : 'warning'" dot>
              {{ r.status === 1 ? '启用' : '停用' }}
            </Badge>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Tunnel.css"></style>
