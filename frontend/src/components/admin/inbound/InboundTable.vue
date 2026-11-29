<script setup>
/**
 * 入站列表：两种视图
 *   - 「按客户端」分组视图（默认）：一行一个客户端，组内列该客户端能看到的入站，标题带数量。
 *     这是管理员真正需要的视角 —— 「sing-box 用户到底能拿到几条」一眼可见。
 *   - 「全部入站」平铺视图：原来的表格，按客户端排序后再按 id。
 *
 * 为什么分组视图要默认：平铺表格里一条「公共组」入站会同时出现在三个客户端里，
 * 光看表格无法回答「某个客户端有几条」。分组视图直接给出每组的条数。
 *
 * 纯展示 + 事件上抛：数据、勾选集合、删除动作都由页面容器持有。
 */
import { computed, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import {
  CLIENT_OPTIONS,
  allowsClient,
  isPublicGroup,
  normalizeTargets,
  targetsLabel,
} from '@/composables/clientMatrix'

const props = defineProps({
  inbounds: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  selectedIds: { type: Array, default: () => [] },
  nodeId: { type: [Number, String], default: null },
  hopSupported: { type: Boolean, default: false },
  hopMinAgentVersion: { type: String, default: '1.0.7' },
})

const emit = defineEmits(['update:selectedIds', 'edit', 'delete', 'hop'])

// 视图模式：默认按客户端分组（这是管理员的主要诉求）
const viewMode = ref('group')

const isSelected = (ib) => props.selectedIds.includes(ib.id)
const allSelected = computed(
  () => props.inbounds.length > 0 && props.selectedIds.length === props.inbounds.length,
)

const toggleSelect = (ib) => {
  emit(
    'update:selectedIds',
    isSelected(ib) ? props.selectedIds.filter((id) => id !== ib.id) : [...props.selectedIds, ib.id],
  )
}

const toggleSelectAll = () => {
  emit('update:selectedIds', allSelected.value ? [] : props.inbounds.map((ib) => ib.id))
}

const openEdit = (ib) => emit('edit', ib)
const remove = (ib) => emit('delete', ib)
const openHop = (ib) => emit('hop', ib)

const protocolLabel = { vless: 'VLESS', vmess: 'VMess', trojan: 'Trojan', shadowsocks: 'SS', hysteria: 'HY2', socks: 'SOCKS', http: 'HTTP', tunnel: 'Tunnel', wireguard: 'WG' }
const protocolVariant = (p) => ({ vless: 'vless', trojan: 'trojan' }[p] || 'info')
const securityVariant = (s) => ({ reality: 'info', tls: 'success' }[s] || 'info')

const CLIENTLESS_PROTOCOLS = ['socks', 'http', 'tunnel', 'wireguard']
const clientLabel = (ib) => {
  if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) return '—'
  return ib.client_count
}

const hopBadge = (ib) => (ib.hy_hop_ports ? `跳跃 ${ib.hy_hop_ports}` : '')

const targetsOf = (ib) => normalizeTargets(ib.client_targets)
const isPublic = (ib) => isPublicGroup(ib.client_targets)
const targetShort = (v) => CLIENT_OPTIONS.find((o) => o.value === v)?.short || v

// ── 分组视图 ──────────────────────────────────────────────────────
//
// 按「下发目标组合」分组，**每条入站只出现一次**。
//
// 为什么不按客户端分组（每条在三个组里各列一遍）：公共组那条会重复三次，
// 列表被拉长一倍还多，管理员反而看不清有多少条入站。
// 「某个客户端总共几条」由顶部总览回答（那是计数，不是重复罗列）。
//
// 组顺序：公共组排最前（最常见），其余按组合里的客户端顺序。
const groups = computed(() => {
  const subscribable = []
  const nonSubscribable = []
  for (const ib of props.inbounds) {
    if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) nonSubscribable.push(ib)
    else subscribable.push(ib)
  }

  // 按归一化后的目标集合分桶（空 = 公共组）
  const buckets = new Map()
  for (const ib of subscribable) {
    const key = targetsOf(ib).join('+') || 'public'
    if (!buckets.has(key)) buckets.set(key, [])
    buckets.get(key).push(ib)
  }

  // 排序键：public 最前，其余按「在 AllClients 里的位次」拼出的字典序
  const orderOf = (key) => {
    if (key === 'public') return '0'
    const idx = key.split('+').map((c) => String(CLIENT_OPTIONS.findIndex((o) => o.value === c)).padStart(2, '0'))
    return '1' + idx.join('')
  }

  const out = [...buckets.entries()]
    .sort((a, b) => (orderOf(a[0]) < orderOf(b[0]) ? -1 : 1))
    .map(([key, items]) => ({
      key,
      // 组名直接用「下发目标」，与行内「下发」列同一口径，不另造概念
      label: key === 'public' ? '公共组（三个客户端都发）' : targetsLabel(items[0].client_targets),
      short: key === 'public' ? '公共组' : targetsLabel(items[0].client_targets),
      items,
      count: items.length,
      isPublic: key === 'public',
    }))

  if (nonSubscribable.length > 0) {
    out.push({
      key: 'non-sub',
      label: '不产出订阅链接',
      short: '不订阅',
      items: nonSubscribable,
      count: nonSubscribable.length,
      isPublic: false,
    })
  }
  return out
})

// 顶部总览：每个客户端实际能拿到几条（公共组计入每个客户端）。
// 这是「计数」不是「罗列」—— 回答「Xray 用户有几条」而不用把同一行重复三遍。
const clientTotals = computed(() =>
  CLIENT_OPTIONS.map((opt) => ({
    key: opt.value,
    short: opt.short,
    count: props.inbounds.filter(
      (ib) => !CLIENTLESS_PROTOCOLS.includes(ib.protocol) && allowsClient(ib.client_targets, opt.value),
    ).length,
  })),
)

// 平铺视图：按「下发客户端」排序，同一客户端的排在一起，再看 id。
const sortedInbounds = computed(() => {
  const keyOf = (ib) => {
    const t = targetsOf(ib)
    if (t.length === 0) return '0-public' // 公共组排最前
    return `1-${t.join('-')}`
  }
  return [...props.inbounds].sort((a, b) => {
    const ka = keyOf(a)
    const kb = keyOf(b)
    if (ka !== kb) return ka < kb ? -1 : 1
    return a.id - b.id
  })
})
</script>

<template>
<Card padding="false">
  <!-- 视图切换 + 分组计数条 -->
  <div class="an-viewbar">
    <div class="an-viewbar-tabs">
      <button
        type="button"
        class="an-tab"
        :class="{ active: viewMode === 'group' }"
        @click="viewMode = 'group'"
      >
        按客户端
      </button>
      <button
        type="button"
        class="an-tab"
        :class="{ active: viewMode === 'flat' }"
        @click="viewMode = 'flat'"
      >
        全部入站
      </button>
    </div>
    <!-- 分组模式下顶部给一行总览：每个客户端实际能拿到几条（公共组计入每个客户端） -->
    <div v-if="viewMode === 'group'" class="an-viewbar-summary">
      <span
        v-for="t in clientTotals"
        :key="t.key"
        class="an-summary-chip"
        :class="{ 'an-summary-chip--zero': t.count === 0 }"
      >
        {{ t.short }} <strong>{{ t.count }}</strong>
      </span>
    </div>
  </div>

  <!-- ── 分组视图 ── -->
  <div v-if="viewMode === 'group'" class="an-groups">
    <div v-for="g in groups" :key="g.key" class="an-group">
      <div class="an-group-head">
        <span class="an-group-name">{{ g.label }}</span>
        <span class="an-group-count">{{ g.count }} 条</span>
      </div>
      <div class="an-table-wrap">
        <table class="an-table">
          <thead>
            <tr>
              <th class="an-check-cell">
                <input
                  type="checkbox"
                  :checked="g.items.length > 0 && g.items.every(isSelected)"
                  :disabled="!g.items.length"
                  title="全选 / 取消本组"
                  @change="g.items.forEach((ib) => { if (!isSelected(ib)) toggleSelect(ib) })"
                />
              </th>
              <th>标识</th>
              <th>协议</th>
              <th>端口</th>
              <th>传输</th>
              <th>安全</th>
              <th>状态</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="ib in g.items" :key="`${g.key}-${ib.id}`">
              <td class="an-check-cell">
                <input type="checkbox" :checked="isSelected(ib)" @change="toggleSelect(ib)" />
              </td>
              <td class="mono">
                {{ ib.tag }}
                <span v-if="ib.remark" class="an-group-remark"> · {{ ib.remark }}</span>
              </td>
              <td><Badge :variant="protocolVariant(ib.protocol)">{{ protocolLabel[ib.protocol] || ib.protocol }}</Badge></td>
              <td class="mono">{{ ib.port }}</td>
              <td class="mono">
                {{ ib.network }}
                <span v-if="hopBadge(ib)" class="an-hop"> · {{ hopBadge(ib) }}</span>
              </td>
              <td>
                <Badge :variant="securityVariant(ib.security)">{{ ib.security === 'reality' ? 'Reality' : ib.security === 'tls' ? 'TLS' : '无' }}</Badge>
              </td>
              <td>
                <Badge :variant="ib.enabled ? 'success' : 'warning'" dot>{{ ib.enabled ? '启用' : '停用' }}</Badge>
              </td>
              <td>
                <div class="ch-actions">
                  <Button
                    v-if="ib.protocol === 'hysteria'"
                    size="sm"
                    variant="ghost"
                    :title="hopSupported ? '端口跳跃（节点侧防火墙）' : `需升级 agent（≥ ${hopMinAgentVersion}）`"
                    :disabled="!hopSupported"
                    @click="openHop(ib)"
                  >
                    <Icon name="activity" :size="16" />
                  </Button>
                  <Button size="sm" variant="ghost" @click="openEdit(ib)"><Icon name="edit" :size="16" /></Button>
                  <Button size="sm" variant="ghost" @click="remove(ib)"><Icon name="trash" :size="16" /></Button>
                </div>
              </td>
            </tr>
            <tr v-if="g.items.length === 0">
              <td colspan="8" class="ch-empty">该分组下没有入站</td>
            </tr>
          </tbody>
        </table>
      </div>
    </div>
  </div>

  <!-- ── 平铺视图 ── -->
  <div v-else class="an-table-wrap">
    <table class="an-table">
      <thead>
        <tr>
          <th class="an-check-cell">
            <input
              type="checkbox"
              :checked="allSelected"
              :disabled="!inbounds.length"
              title="全选 / 取消全选"
              @change="toggleSelectAll"
            />
          </th>
          <th>标识</th>
          <th>备注</th>
          <th>协议</th>
          <th>端口</th>
          <th>传输</th>
          <th>安全</th>
          <th>下发客户端</th>
          <th>用户数</th>
          <th>状态</th>
          <th>操作</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="ib in sortedInbounds" :key="ib.id">
          <td class="an-check-cell">
            <input type="checkbox" :checked="isSelected(ib)" @change="toggleSelect(ib)" />
          </td>
          <td class="mono">{{ ib.tag }}</td>
          <td>{{ ib.remark || '—' }}</td>
          <td><Badge :variant="protocolVariant(ib.protocol)">{{ protocolLabel[ib.protocol] || ib.protocol }}</Badge></td>
          <td class="mono">{{ ib.port }}</td>
          <td class="mono">
            {{ ib.network }}
            <span v-if="hopBadge(ib)" class="an-hop"> · {{ hopBadge(ib) }}</span>
          </td>
          <td>
            <Badge :variant="securityVariant(ib.security)">{{ ib.security === 'reality' ? 'Reality' : ib.security === 'tls' ? 'TLS' : '无' }}</Badge>
          </td>
          <td>
            <span v-if="isPublic(ib)" class="an-targets--public" title="不限制：三个客户端都下发">公共组</span>
            <span v-else class="an-targets-mono" :title="targetsOf(ib).map(targetShort).join(' / ')">
              {{ targetsOf(ib).map(targetShort).join(' / ') }}
            </span>
          </td>
          <td class="mono">{{ clientLabel(ib) }}</td>
          <td>
            <Badge :variant="ib.enabled ? 'success' : 'warning'" dot>{{ ib.enabled ? '启用' : '停用' }}</Badge>
          </td>
          <td>
            <div class="ch-actions">
              <Button
                v-if="ib.protocol === 'hysteria'"
                size="sm"
                variant="ghost"
                :title="hopSupported ? '端口跳跃（节点侧防火墙）' : `需升级 agent（≥ ${hopMinAgentVersion}）`"
                :disabled="!hopSupported"
                @click="openHop(ib)"
              >
                <Icon name="activity" :size="16" />
              </Button>
              <Button size="sm" variant="ghost" @click="openEdit(ib)"><Icon name="edit" :size="16" /></Button>
              <Button size="sm" variant="ghost" @click="remove(ib)"><Icon name="trash" :size="16" /></Button>
            </div>
          </td>
        </tr>
        <tr v-if="!loading && inbounds.length === 0">
          <td colspan="11" class="ch-empty">{{ nodeId ? '该节点还没有入站 —— 点右上角「新建入站」开始' : '请先在上方选择一个 xray 节点' }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</Card>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayInbounds.css"></style>
