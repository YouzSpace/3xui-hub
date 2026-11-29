<script setup>
/**
 * 转发规则表格（纯展示：勾选 / 启停 / 编辑 / 删除都只 emit，不自己发请求）。
 *
 * 页面拆分原因：Forward.vue 同时管数据、筛选、批量、导入导出已经很满，
 * 表格这一块模板再加进来就超了单文件行数上限。这里只接收算好的行与状态。
 */
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import {
  statusOf,
} from './forwardModel'
import {
  forwardFlowText,
  portChipText,
  strategyLabel,
} from './forwardDisplay'

const props = defineProps({
  // 已经过筛选 / 搜索的行
  rows: { type: Array, default: () => [] },
  // 全部行（判断空状态文案用：有数据但筛没了 vs 一条都没有）
  hasAnyRows: { type: Boolean, default: false },
  selectedIds: { type: Array, default: () => [] },
  allVisibleSelected: { type: Boolean, default: false },
  togglingId: { type: [Number, String], default: null },
  pendingDeleteId: { type: [Number, String], default: null },
  loading: { type: Boolean, default: false },
  loadError: { type: String, default: '' },
  nodeNameOf: { type: Function, required: true },
})

const emit = defineEmits(['toggle-row', 'toggle-all', 'toggle-status', 'edit', 'remove'])

const isSelected = (f) => props.selectedIds.includes(f.id)

/** 连接数列展示配置上限（后端没有实时连接数接口）。 */
const connLimits = (f) => {
  const total = Number(f.max_conn) || 0
  const perIp = Number(f.ip_max_conn) || 0
  if (!total && !perIp) return '不限'
  return `总 ${total || '∞'} · IP ${perIp || '∞'}`
}
</script>

<template>
  <div class="admin-table-wrap">
    <table class="admin-table fw-table">
      <thead>
        <tr>
          <th class="fw-check-cell">
            <input
              type="checkbox"
              aria-label="全选当前列表"
              :checked="allVisibleSelected"
              :disabled="!rows.length"
              @change="emit('toggle-all')"
            />
          </th>
          <th>名称</th>
          <th>所属线路</th>
          <th>落地地址</th>
          <th>入口端口</th>
          <th class="fw-num">上下行流量</th>
          <th class="fw-num" title="配置的连接数上限（总 / 单 IP）；实时连接数后端暂未提供">连接数上限</th>
          <th>状态</th>
          <th class="fw-ops">操作</th>
        </tr>
      </thead>
      <tbody>
        <tr v-for="f in rows" :key="f.id" data-test="forward-row">
          <td class="fw-check-cell">
            <input type="checkbox" :checked="isSelected(f)" @change="emit('toggle-row', f.id)" />
          </td>
          <td>
            <div class="fw-name">
              <span class="fw-name-text" :title="f.name">{{ f.name }}</span>
              <Badge v-if="f.strategy !== 'fifo'" variant="info">{{ strategyLabel(f.strategy) }}</Badge>
            </div>
          </td>
          <td class="fw-dim">{{ f.tunnel_name || `#${f.tunnel_id}` }}</td>
          <td class="fw-mono" :title="f.remote_addr">{{ f.remote_addr }}</td>
          <td>
            <div v-if="f.ports && f.ports.length" class="fw-chips">
              <span
                v-for="p in f.ports"
                :key="p.id ?? `${p.node_id}:${p.port}`"
                class="fw-chip"
                :title="portChipText(p, nodeNameOf)"
              >{{ portChipText(p, nodeNameOf) }}</span>
            </div>
            <span v-else class="fw-dim">未设置</span>
          </td>
          <td class="fw-num fw-mono">{{ forwardFlowText(f) }}</td>
          <td class="fw-num fw-dim">{{ connLimits(f) }}</td>
          <td>
            <span class="fw-status" :class="`fw-status--${statusOf(f).key}`">{{ statusOf(f).label }}</span>
          </td>
          <td class="fw-ops">
            <div class="ch-actions-4">
              <button
                class="fw-icon-btn"
                type="button"
                :disabled="togglingId === f.id"
                :title="Number(f.status) === 1 ? '停用' : '启用'"
                @click="emit('toggle-status', f)"
              >
                <Icon :name="Number(f.status) === 1 ? 'eye-off' : 'check'" :size="16" />
              </button>
              <button class="fw-icon-btn" type="button" title="编辑" @click="emit('edit', f)">
                <Icon name="edit" :size="16" />
              </button>
              <button
                class="fw-icon-btn fw-icon-btn--danger"
                type="button"
                :disabled="pendingDeleteId === f.id"
                title="删除"
                @click="emit('remove', f)"
              >
                <Icon name="trash" :size="16" />
              </button>
            </div>
          </td>
        </tr>
        <tr v-if="loadError">
          <td colspan="9" class="ch-empty">加载失败：{{ loadError }}</td>
        </tr>
        <tr v-else-if="loading">
          <td colspan="9" class="ch-empty">加载中…</td>
        </tr>
        <tr v-else-if="!rows.length">
          <td colspan="9" class="ch-empty">
            {{ hasAnyRows ? '没有匹配的规则，换个筛选条件试试' : '还没有转发规则 —— 点右上角「新建规则」开始' }}
          </td>
        </tr>
      </tbody>
    </table>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Forward.css"></style>
