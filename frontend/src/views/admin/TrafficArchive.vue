<script setup>
/**
 * Admin · 流量记录（最近 30 天滚动历史，只读）。
 *
 * 后端：internal/handler/admin/traffic_history.go（GET /admin-api/traffic-history）
 *  - 数据来自 user_traffic_daily_history：最近 30 个北京时间自然日、各用户/节点的每日流量，
 *    随节点流量同步实时累加，保留任务自动滚动清理；
 *  - 三个筛选（用户 ID / 节点 ID / 日期范围）都可省略，日期是闭区间；
 *  - 每页默认 50 条、上限 200（后端口径）。
 *
 * 用于后台对账，所以表格只呈现事实：流量三列按字节换算成可读单位，
 * 记录时没读到用户名/节点名的行显示「—」，不猜测补全。
 *
 * 分页没用 usePagedList：那套约定是「data 是数组、分页信息挂在数组的 .pagination」，
 * 记录接口回的是 { items, total, page, per_page }，所以这里自管 page / total，
 * 翻页控件仍复用 Pagination 组件。
 */
import { ref, computed, onMounted } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Pagination from '@/components/ui/Pagination.vue'
import Skeleton from '@/components/ui/Skeleton.vue'
import { adminApi } from '@/api/admin'
import { formatBytes } from '@/utils/format'

const PER_PAGE = 50

const list = ref([])
const total = ref(0)
const page = ref(1)
const loading = ref(false)
const loadError = ref('')
let loadSeq = 0

// 筛选输入框里的值；只有点「查询」才生效（避免每敲一个字符就发一次请求）
const filters = ref({ user_id: '', node_id: '', date_from: '', date_to: '' })
// 当前生效的筛选：翻页时要原样带上，否则第 2 页就变成「全量第 2 页」了
const applied = ref({ ...filters.value })

const pageCount = computed(() => Math.max(1, Math.ceil(total.value / PER_PAGE)))
// 用户/节点 ID 是数字输入：非纯数字时按「未填」处理（不清空已生效的筛选，只不发这个条件）
const idParam = (v) => (/^\d+$/.test(v) && Number(v) > 0 ? v : '')
const hasFilter = computed(() => Object.values(applied.value).some((v) => v !== ''))

// 字节列：缺失（null）不兜底成 0，直接显示占位符；0 是真实数据，照常显示 0 B
const bytes = (v) => (v === null || v === undefined ? '—' : formatBytes(Number(v)))
const text = (v) => v || '—'

const load = async () => {
  loading.value = true
  loadError.value = ''
  // 请求序号：筛选点得快时，先发的慢响应不能覆盖后发的快响应（列表与筛选对不上）
  const seq = ++loadSeq
  try {
    const params = { page: page.value, per_page: PER_PAGE }
    for (const [k, v] of Object.entries(applied.value)) {
      if (v !== '') params[k] = v
    }
    const res = await adminApi.trafficHistory(params)
    if (seq !== loadSeq) return
    list.value = Array.isArray(res?.items) ? res.items : []
    total.value = Number(res?.total || 0)
  } catch (e) {
    if (seq !== loadSeq) return
    list.value = []
    total.value = 0
    loadError.value = e.message || '加载失败'
  } finally {
    if (seq === loadSeq) loading.value = false
  }
}

/** 点「查询」：筛选生效并回到第 1 页 */
const applyFilters = () => {
  applied.value = {
    user_id: idParam(filters.value.user_id.trim()),
    node_id: idParam(filters.value.node_id.trim()),
    date_from: filters.value.date_from,
    date_to: filters.value.date_to,
  }
  if (page.value !== 1) {
    page.value = 1
  }
  load()
}

const resetFilters = () => {
  filters.value = { user_id: '', node_id: '', date_from: '', date_to: '' }
  applyFilters()
}

const goPage = (delta) => {
  const next = page.value + delta
  if (next < 1 || next > pageCount.value) return
  page.value = next
  load()
}

onMounted(load)
</script>

<template>
  <div class="tarc">
    <div class="tarc-head">
      <div>
        <h1 class="tarc-title">流量记录</h1>
        <p class="tarc-sub">
          最近 30 天各用户、各节点的每日流量记录（北京时间自然日，自动滚动保留）。可按用户、节点或日期筛选对账。
        </p>
      </div>
      <Button variant="secondary" size="sm" :loading="loading" @click="load">
        <Icon name="refresh" :size="14" /> 刷新
      </Button>
    </div>

    <Card class="tarc-filters">
      <div class="tarc-filter-row">
        <label class="tarc-filter">
          <span>用户 ID</span>
          <Input v-model="filters.user_id" inputmode="numeric" placeholder="全部用户" class="tarc-input" />
        </label>
        <label class="tarc-filter">
          <span>节点 ID</span>
          <Input v-model="filters.node_id" inputmode="numeric" placeholder="全部节点" class="tarc-input" />
        </label>
        <label class="tarc-filter">
          <span>开始日期</span>
          <Input v-model="filters.date_from" type="date" class="tarc-input tarc-input--date" />
        </label>
        <label class="tarc-filter">
          <span>结束日期</span>
          <Input v-model="filters.date_to" type="date" class="tarc-input tarc-input--date" />
        </label>
        <div class="tarc-filter-actions">
          <Button variant="primary" size="sm" :disabled="loading" @click="applyFilters">查询</Button>
          <Button v-if="hasFilter" variant="secondary" size="sm" :disabled="loading" @click="resetFilters">
            清除筛选
          </Button>
        </div>
      </div>
    </Card>

    <Card :padding="false">
      <div class="admin-table-wrap">
        <table class="admin-table">
          <thead>
            <tr>
              <th>用户</th>
              <th>节点</th>
              <th>日期</th>
              <th class="tarc-num">上行</th>
              <th class="tarc-num">下行</th>
              <th class="tarc-num">计费流量</th>
              <th>更新时间</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="r in list" :key="r.id">
              <td>
                <div class="tarc-primary" :title="r.user_name || ''">{{ text(r.user_name) }}</div>
                <div class="cell-muted">ID {{ r.user_id }}</div>
              </td>
              <td>
                <div class="tarc-primary" :title="r.node_name || ''">{{ text(r.node_name) }}</div>
                <div class="cell-muted">ID {{ r.node_id }}</div>
              </td>
              <td class="cell-nowrap">{{ r.date || '—' }}</td>
              <td class="tarc-num cell-nowrap">{{ bytes(r.up_delta) }}</td>
              <td class="tarc-num cell-nowrap">{{ bytes(r.down_delta) }}</td>
              <td class="tarc-num cell-nowrap tarc-weighted">{{ bytes(r.weighted_delta) }}</td>
              <td class="cell-nowrap cell-muted">{{ r.updated_at || '—' }}</td>
            </tr>
            <tr v-if="loadError">
              <td colspan="7" class="ch-empty">
                加载失败：{{ loadError }}
                <Button variant="secondary" size="sm" @click="load">重试</Button>
              </td>
            </tr>
            <tr v-else-if="!list.length">
              <td colspan="7" class="ch-empty">
                <Skeleton v-if="loading" :rows="5" height="32px" />
                <template v-else>{{ hasFilter ? '没有符合条件的记录' : '暂无流量记录' }}</template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <Pagination
      :page="page"
      :last-page="pageCount"
      :total="total"
      :loading="loading"
      @prev="goPage(-1)"
      @next="goPage(1)"
    />
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/TrafficArchive.css"></style>
