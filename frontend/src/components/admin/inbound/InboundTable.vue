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
import { isPublicGroup } from '@/composables/clientMatrix'
// 分桶口径与节点页（节点一级页面）共用一份：两处各写一套会出现「同一批入站分成不同的组」。
import {
  CLIENTLESS_PROTOCOLS,
  clientShort as targetShort,
  clientTotals as totalsOf,
  groupByTargets,
  sortByTargets,
  targetsOf,
} from '@/composables/inboundGroups'

const props = defineProps({
  inbounds: { type: Array, default: () => [] },
  loading: { type: Boolean, default: false },
  selectedIds: { type: Array, default: () => [] },
  nodeId: { type: [Number, String], default: null },
  hopSupported: { type: Boolean, default: false },
  hopMinAgentVersion: { type: String, default: '1.0.7' },
  // 节点页（一级页面）跨服务器聚合：显示「服务器」列，勾选/操作按全局 id（不是单节点 id）。
  showServer: { type: Boolean, default: false },
  // 单条启用/停用：容器传进来才显示开关；nodeId 单节点模式下不传（保持旧行为）。
  onToggle: { type: Function, default: null },
  togglingId: { type: [Number, String], default: null },
})

const emit = defineEmits(['update:selectedIds', 'edit', 'delete', 'hop', 'relay', 'share'])

/** 勾选键：跨节点聚合时用「节点:入站」，单节点模式仍用原 id（旧测试与旧调用不变）。 */
const keyOf = (ib) => (props.showServer ? `${ib.__nodeId ?? ib.node_id}:${ib.id}` : ib.id)

const showToggle = (ib) => typeof props.onToggle === 'function' && ib.__nodeId != null

// 视图模式：默认按客户端分组（这是管理员的主要诉求）
const viewMode = ref('group')

const isSelected = (ib) => props.selectedIds.includes(keyOf(ib))
const allSelected = computed(
  () => props.inbounds.length > 0 && props.selectedIds.length === props.inbounds.length,
)

const toggleSelect = (ib) => {
  const k = keyOf(ib)
  emit(
    'update:selectedIds',
    isSelected(ib) ? props.selectedIds.filter((id) => id !== k) : [...props.selectedIds, k],
  )
}

const toggleSelectAll = () => {
  emit('update:selectedIds', allSelected.value ? [] : props.inbounds.map(keyOf))
}

const openEdit = (ib) => emit('edit', ib)
const remove = (ib) => emit('delete', ib)
const openHop = (ib) => emit('hop', ib)

const protocolLabel = { vless: 'VLESS', vmess: 'VMess', trojan: 'Trojan', shadowsocks: 'SS', hysteria: 'HY2', socks: 'SOCKS', http: 'HTTP', tunnel: 'Tunnel', wireguard: 'WG' }
const protocolVariant = (p) => ({ vless: 'vless', trojan: 'trojan' }[p] || 'info')
const securityVariant = (s) => ({ reality: 'info', tls: 'success' }[s] || 'info')

const clientLabel = (ib) => {
  if (CLIENTLESS_PROTOCOLS.includes(ib.protocol)) return '—'
  return ib.client_count
}

const hopBadge = (ib) => (ib.hy_hop_ports ? `跳跃 ${ib.hy_hop_ports}` : '')

const isPublic = (ib) => isPublicGroup(ib.client_targets)

// ── 分组视图 ──────────────────────────────────────────────────────
//
// 按「下发目标组合」分组，**每条入站只出现一次**（口径见 composables/inboundGroups.js）。
//
// 为什么不按客户端分组（每条在三个组里各列一遍）：公共组那条会重复三次，
// 列表被拉长一倍还多，管理员反而看不清有多少条入站。
// 「某个客户端总共几条」由顶部总览回答（那是计数，不是重复罗列）。
const groups = computed(() => groupByTargets(props.inbounds))

// 顶部总览：每个客户端实际能拿到几条（公共组计入每个客户端）。
// 这是「计数」不是「罗列」—— 回答「Xray 用户有几条」而不用把同一行重复三遍。
const clientTotals = computed(() => totalsOf(props.inbounds))

// 平铺视图：按「下发客户端」排序，同一客户端的排在一起，再看 id。
const sortedInbounds = computed(() => sortByTargets(props.inbounds, keyOf))

const serverName = (ib) => ib.__nodeName || ib.node_name || '—'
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
              <th v-if="showServer">服务器</th>
              <th>协议</th>
              <th>端口</th>
              <th>传输</th>
              <th>安全</th>
              <th>状态</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="ib in g.items" :key="`${g.key}-${keyOf(ib)}`">
              <td class="an-check-cell">
                <input type="checkbox" :checked="isSelected(ib)" @change="toggleSelect(ib)" />
              </td>
              <td class="mono">
                {{ ib.tag }}
                <span v-if="ib.remark" class="an-group-remark"> · {{ ib.remark }}</span>
              </td>
              <td v-if="showServer" class="an-server-cell">{{ serverName(ib) }}</td>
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
                  <label v-if="showToggle(ib)" class="ch-switch an-toggle" :title="ib.enabled ? '停用' : '启用'">
                    <input
                      type="checkbox"
                      class="ch-switch-input"
                      :checked="ib.enabled"
                      :disabled="togglingId === ib.id"
                      @change="onToggle(ib)"
                    />
                    <span class="ch-switch-slider"></span>
                  </label>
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
                  <Button size="sm" variant="ghost" title="配中转" @click="emit('relay', ib)"><Icon name="send" :size="16" /></Button>
                  <Button size="sm" variant="ghost" title="分享" @click="emit('share', ib)"><Icon name="copy" :size="16" /></Button>
                  <Button size="sm" variant="ghost" @click="openEdit(ib)"><Icon name="edit" :size="16" /></Button>
                  <Button size="sm" variant="ghost" @click="remove(ib)"><Icon name="trash" :size="16" /></Button>
                </div>
              </td>
            </tr>
            <tr v-if="g.items.length === 0">
              <td :colspan="showServer ? 9 : 8" class="ch-empty">该分组下没有入站</td>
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
          <th v-if="showServer">服务器</th>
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
        <tr v-for="ib in sortedInbounds" :key="keyOf(ib)">
          <td class="an-check-cell">
            <input type="checkbox" :checked="isSelected(ib)" @change="toggleSelect(ib)" />
          </td>
          <td class="mono">{{ ib.tag }}</td>
          <td>{{ ib.remark || '—' }}</td>
          <td v-if="showServer" class="an-server-cell">{{ serverName(ib) }}</td>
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
              <label v-if="showToggle(ib)" class="ch-switch an-toggle" :title="ib.enabled ? '停用' : '启用'">
                <input
                  type="checkbox"
                  class="ch-switch-input"
                  :checked="ib.enabled"
                  :disabled="togglingId === ib.id"
                  @change="onToggle(ib)"
                />
                <span class="ch-switch-slider"></span>
              </label>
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
          <td :colspan="showServer ? 12 : 11" class="ch-empty">{{ nodeId ? '该节点还没有入站 —— 点右上角「新建入站」开始' : '请先在上方选择一个 xray 节点' }}</td>
        </tr>
      </tbody>
    </table>
  </div>
</Card>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayInbounds.css"></style>
