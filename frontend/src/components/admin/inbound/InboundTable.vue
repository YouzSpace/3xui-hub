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
// 每个客户端一组；一条入站可能同时出现在多组里（公共组 = 三组都出现），
// 这是刻意的 —— 分组回答的是「这个客户端能拿到什么」，不是「这条入站属于谁」。
//
// 另外单列一个「不进订阅」组：socks/http/tunnel/wireguard 不产出链接，
// 放进客户端组里会让人误以为它们也会出现在订阅里。
const groups = computed(() => {
  const subscribable = []
  const nonSubscribable = []
  for (const ib of props.inbounds) {
    if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) nonSubscribable.push(ib)
    else subscribable.push(ib)
  }

  const out = CLIENT_OPTIONS.map((opt) => {
    const list = subscribable.filter((ib) => allowsClient(ib.client_targets, opt.value))
    return {
      key: opt.value,
      label: opt.label,
      short: opt.short,
      items: list,
      count: list.length,
      // 这一组里有多少条是「公共组」下发的（三家都发），便于区分专发与共用
      publicCount: list.filter((ib) => isPublic(ib)).length,
    }
  })

  if (nonSubscribable.length > 0) {
    out.push({
      key: 'non-sub',
      label: '不产出订阅链接',
      short: '不订阅',
      items: nonSubscribable,
      count: nonSubscribable.length,
      publicCount: 0,
    })
  }
  return out
})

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
    <!-- 分组模式下顶部给一行总览：一眼看到每个客户端各几条 -->
    <div v-if="viewMode === 'group'" class="an-viewbar-summary">
      <span
        v-for="g in groups"
        :key="g.key"
        class="an-summary-chip"
        :class="{ 'an-summary-chip--zero': g.count === 0 }"
      >
        {{ g.short }} <strong>{{ g.count }}</strong>
      </span>
    </div>
  </div>

  <!-- ── 分组视图 ── -->
  <div v-if="viewMode === 'group'" class="an-groups">
    <div v-for="g in groups" :key="g.key" class="an-group">
      <div class="an-group-head">
        <span class="an-group-name">{{ g.label }}</span>
        <span class="an-group-count">
          {{ g.count }} 条
          <span v-if="g.publicCount > 0" class="an-group-sub">（其中 {{ g.publicCount }} 条公共组）</span>
        </span>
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
              <th>下发</th>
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
                <span v-if="isPublic(ib)" class="an-targets--public">公共组</span>
                <span v-else class="an-targets-mono">{{ targetsLabel(ib.client_targets) }}</span>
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
              <td colspan="9" class="ch-empty">
                该客户端当前没有任何入站 —— 它拉订阅会拿到空列表
              </td>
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
