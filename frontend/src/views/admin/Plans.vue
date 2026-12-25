<script setup>
/**
 * Admin 套餐管理：表格 + 创建/编辑 Modal + 删除。
 * 两种类型：周期套餐（period）、总量套餐（total）。
 * 列表分页：每页 50 条，页码走 ?page=（刷新/切页回来不丢页）。
 */
import { ref, watch, computed, onMounted } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import Modal from '@/components/ui/Modal.vue'
import Icon from '@/components/ui/Icon.vue'
import Pagination from '@/components/ui/Pagination.vue'
import Skeleton from '@/components/ui/Skeleton.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import { usePagedList } from '@/composables/usePagedList'
import { adminUrl } from '@/utils/adminPath'

const toast = useToast()
const plans = ref([])
const thirdSubs = ref([]) // 第三方订阅选项（勾选进套餐用）
const regions = ref([]) // 地区列表（套餐「隔离组」勾选 + 列表列显示组名）

const { page, loading, loadError, pagination, hasPrev, hasNext, prev, next, fetchPage } = usePagedList()

const modalOpen = ref(false)
const editing = ref(null)
const saving = ref(false)
const saved = ref(false)
const form = ref({
  name: '',
  price: 0,
  reset_price: 0,
  // 允许用户自助重置流量（plans.reset_enabled）：关闭时用户端不显示按钮、后端拒绝下单
  reset_enabled: false,
  type: 'period',
  months: 1,
  monthly_traffic_gb: 0,
  period_traffic_gb: 0,
  total_traffic_gb: 0,
  include_local: true,
  third_ids: [],
  // 组级下发：严格组 / 该组内单台服务器的勾选（后端 plans.plan_grants）
  grants: { regions: [], nodes: [], inbounds: [] },
})
const GB = 1024 * 1024 * 1024
const typeOptions = [
  { label: '周期套餐', value: 'period' },
  { label: '总量套餐', value: 'total' },
]
// 纯第三方套餐（没勾本地节点、勾了第三方线路）：第三方不管流量只管时间
//  → 锁定为周期套餐，流量字段藏掉归零，只改天数
const pureThird = computed(() => !form.value.include_local && form.value.third_ids.length > 0)

// 纯第三方时联动：强制周期 + 流量归零；取消纯第三方时恢复默认流量字段
watch(pureThird, (on) => {
  if (on) {
    form.value.type = 'period'
    form.value.monthly_traffic_gb = 0
    form.value.total_traffic_gb = 0
  }
})

const fmtBytes = (b) => {
  if (!b || b < 0 || !Number.isFinite(b)) return '0'
  const u = ['B', 'KB', 'MB', 'GB', 'TB', 'PB', 'EB']
  const raw = Math.floor(Math.log(b || 1) / Math.log(1024))
  const i = Math.max(0, Math.min(raw, u.length - 1))
  return `${(b / Math.pow(1024, i)).toFixed(i ? 2 : 0)} ${u[i]}`
}

const fmtPrice = (p) => {
  if (!p && p !== 0) return '—'
  return p > 0 ? `¥${p}` : '免费'
}

const load = async () => {
  const res = await fetchPage((params, config) => adminApi.listPlans(params, config))
  if (res) plans.value = res
}

// 第三方订阅选项（套餐弹窗里勾选用）；没有接入过第三方时列表为空，弹窗自动隐藏该栏
const loadThirdSubs = async () => {
  try {
    const data = await adminApi.listThirdParty()
    thirdSubs.value = (data?.items ?? []).filter((s) => s.enabled)
  } catch {
    // 第三方接口挂了不影响套餐页本身
  }
}

// 地区列表（套餐「隔离组」勾选 + 列表列显示组名）
// 后端 GET /admin-api/regions 回 { regions: [...] }，也兼容直接给数组的形态；
// 地区接口挂了只让多选区空着，不能连累套餐列表。
const loadRegions = async () => {
  try {
    const data = await adminApi.listRegions()
    regions.value = Array.isArray(data) ? data : (data?.regions ?? [])
  } catch {
    regions.value = []
  }
}

const regionName = (id) => regions.value.find((r) => r.id === id)?.name || ''

// 列表「隔离组」列口径（组级下发模型）：
//   一个都不勾 = 只拿裸机 + 默认组（绝大多数套餐就是这样）；
//   勾了就列组名，超过 3 个补「+N」；组被删了只报个数，别谎报「全部」。
const grantsLabel = (p) => {
  const ids = p?.plan_grants?.regions ?? []
  const nodeCount = (p?.plan_grants?.nodes ?? []).length
  if (!ids.length && !nodeCount) return '无（仅默认组）'
  const names = ids.map(regionName).filter(Boolean)
  let text = !ids.length
    ? ''
    : (names.length ? names.slice(0, 3).join('、') + (names.length > 3 ? ` +${names.length - 3}` : '')
                    : `已选 ${ids.length} 个组`)
  if (nodeCount) text = text ? `${text} +${nodeCount} 台` : `${nodeCount} 台`
  return text
}

// ===== 组级下发：严格组勾选（plans.plan_grants）=====
// 严格勾选是附加项：勾选内容永远下发；公共线路（裸机 / 默认组）由「本地节点」开关决定，
// 与勾选互不影响（2026-12-14 附加语义）。
//
// 两种粒度，**互相独立**：
//   - 勾「整组」  → 写 regions[]，该组全部机器都给；
//   - 展开选「单台」→ 写 nodes[]，只给选中的几台。
// 展开/收起 是纯 UI 状态，与「勾没勾整组」解耦 —— 否则「只想要 1、3 两台」
// 会被迫先勾整组（等于全给），单台选择就永远表达不出来。
const strictRegions = computed(() => regions.value.filter((r) => !!r.strict))
// 严格组的节点列表（按地区 id 缓存），展开时懒加载。
const strictRegionNodes = ref({})
// 严格组里「直接归属的端口」（入站）——机器不在该组、只有端口归过来时，仍要能勾到。
const strictRegionPorts = ref({})
// 展开状态（与勾选无关）
const grantsExpanded = ref({})
const toggleExpandRegion = async (id) => {
  grantsExpanded.value = { ...grantsExpanded.value, [id]: !grantsExpanded.value[id] }
  if (grantsExpanded.value[id]) await loadStrictRegionContents(id)
}
const toggleGrantsRegion = async (id) => {
  const arr = form.value.grants.regions
  const i = arr.indexOf(id)
  if (i >= 0) {
    arr.splice(i, 1)
    return
  }
  arr.push(id)
  // 整组已全给，组内单台/单端口勾选就失去意义：清掉，避免「取消整组后突然留下几台」的迷惑状态
  const ids = new Set((strictRegionNodes.value[id] ?? []).map((n) => n.id))
  form.value.grants.nodes = form.value.grants.nodes.filter((nid) => !ids.has(nid))
  const portIDs = new Set((strictRegionPorts.value[id] ?? []).map((p) => p.id))
  form.value.grants.inbounds = (form.value.grants.inbounds ?? []).filter((iid) => !portIDs.has(iid))
  await loadStrictRegionContents(id)
  // 勾了整组自动展开，让管理员看到组里到底有哪些机器
  grantsExpanded.value = { ...grantsExpanded.value, [id]: true }
}
// loadStrictRegionContents 一次拉齐「机器 + 端口」：两者都要，才能解释清楚这组里有啥。
const loadStrictRegionContents = async (id) => {
  await Promise.all([loadStrictRegionNodes(id), loadStrictRegionPorts(id)])
}
const loadStrictRegionNodes = async (id) => {
  if (strictRegionNodes.value[id]) return
  try {
    const data = await adminApi.listRegionNodes(id)
    strictRegionNodes.value = { ...strictRegionNodes.value, [id]: data?.nodes ?? [] }
  } catch {
    strictRegionNodes.value = { ...strictRegionNodes.value, [id]: [] }
  }
}
const loadStrictRegionPorts = async (id) => {
  if (strictRegionPorts.value[id]) return
  try {
    const data = await adminApi.listRegionPorts(id)
    strictRegionPorts.value = { ...strictRegionPorts.value, [id]: data?.inbounds ?? [] }
  } catch {
    strictRegionPorts.value = { ...strictRegionPorts.value, [id]: [] }
  }
}
// hasAnyGrants：套餐是否勾了任何「隔离组」内容（整组 / 单台 / 单端口）。
// 它决定「订阅会不会为空」——只勾隔离组也是合法套餐（纯严格组/静态套餐）。
const hasAnyGrants = computed(
  () =>
    form.value.grants.regions.length > 0 ||
    form.value.grants.nodes.length > 0 ||
    (form.value.grants.inbounds ?? []).length > 0,
)
const grantsRegionChecked = (id) => form.value.grants.regions.includes(id)
const grantsNodeChecked = (id) => form.value.grants.nodes.includes(id)
const toggleGrantsNode = (id) => {
  const arr = form.value.grants.nodes
  const i = arr.indexOf(id)
  if (i >= 0) arr.splice(i, 1)
  else arr.push(id)
}
const grantsPortChecked = (id) => (form.value.grants.inbounds ?? []).includes(id)
const toggleGrantsPort = (id) => {
  if (!form.value.grants.inbounds) form.value.grants.inbounds = []
  const arr = form.value.grants.inbounds
  const i = arr.indexOf(id)
  if (i >= 0) arr.splice(i, 1)
  else arr.push(id)
}

// 列表列口径：不勾 = 全部；超过 3 个只列前 3 个再补「+N」

watch(page, load)

const openCreate = () => {
  editing.value = null
  form.value = {
    name: '',
    price: 0,
    reset_price: 0,
    reset_enabled: false,
    type: 'period',
    months: 1,
    monthly_traffic_gb: 0,
    period_traffic_gb: 0,
    total_traffic_gb: 0,
    include_local: true,
    third_ids: [],
    grants: { regions: [], nodes: [], inbounds: [] },
  }
  loadThirdSubs()
  loadRegions()
  modalOpen.value = true
}

const openEdit = (p) => {
  editing.value = p
  form.value = {
    name: p.name,
    price: p.price || 0,
    reset_price: p.reset_price || 0,
    reset_enabled: p.reset_enabled === true,
    type: p.type,
    months: p.months || 1,
    monthly_traffic_gb: p.monthly_traffic ? Math.round((p.monthly_traffic / GB) * 100) / 100 : 0,
    period_traffic_gb: p.period_traffic ? Math.round((p.period_traffic / GB) * 100) / 100 : 0,
    total_traffic_gb: p.total_traffic ? Math.round((p.total_traffic / GB) * 100) / 100 : 0,
    include_local: p.include_local !== false,
    third_ids: [...(p.third_party_sub_ids ?? [])],
    grants: {
      regions: [...(p.plan_grants?.regions ?? [])],
      nodes: [...(p.plan_grants?.nodes ?? [])],
      inbounds: [...(p.plan_grants?.inbounds ?? [])],
    },
  }
  loadThirdSubs()
  loadRegions()
  // 编辑时把所有严格组展开并拉出机器列表：这样才能看清这张套餐到底勾了哪几台
  //（只勾了单台、没勾整组时，光看复选框是看不出来的）。
  for (const r of strictRegions.value) {
    grantsExpanded.value = { ...grantsExpanded.value, [r.id]: true }
    loadStrictRegionContents(r.id)
  }
  modalOpen.value = true
}

const save = async () => {
  if (saving.value || saved.value) return
  saving.value = true
  try {    const payload = {
      name: form.value.name,
      price: Number(form.value.price),
      reset_price: Number(form.value.reset_price),
      // 自助重置是套餐级开关：关 = 用户端不显示按钮、后端 create-reset 直接拒绝
      reset_enabled: !!form.value.reset_enabled,
      type: form.value.type,
      include_local: !!form.value.include_local,
      third_party_sub_ids: [...form.value.third_ids],
      // 组级下发：只提交「隔离组 / 单台」勾选。都不勾传 null（= 只拿裸机 + 默认组）。
      // 老的「可用地区」(region_ids) 已不再由本页维护：不传 = 后端保持原值不动。
      plan_grants:
        form.value.grants.regions.length ||
        form.value.grants.nodes.length ||
        (form.value.grants.inbounds ?? []).length
          ? {
              regions: [...form.value.grants.regions],
              nodes: [...form.value.grants.nodes],
              inbounds: [...(form.value.grants.inbounds ?? [])],
            }
          : null,
    }
    if (form.value.type === 'period') {
      payload.months = Number(form.value.months)
      payload.monthly_traffic = Math.round(Number(form.value.monthly_traffic_gb) * GB)
      payload.period_traffic = Math.round(Number(form.value.monthly_traffic_gb) * Number(form.value.months) * GB)
    } else {
      payload.total_traffic = Math.round(Number(form.value.total_traffic_gb) * GB)
    }

    if (editing.value) {
      await adminApi.updatePlan(editing.value.id, payload)
      toast.success('已更新')
    } else {
      await adminApi.createPlan(payload)
      toast.success('已创建')
    }
    // 成功反馈：按钮短暂变对勾（Submit Morph 成功段），再关弹窗
    saved.value = true
    setTimeout(() => {
      saved.value = false
      modalOpen.value = false
    }, 900)
    await load()
  } catch (e) {
    toast.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

const deactivate = async (p) => {
  if (!confirm(`下架套餐「${p.name}」？已购用户可继续正常使用。`)) return
  try {
    await adminApi.deactivatePlan(p.id)
    // 撤销：重新上架（下架可反悔）
    toast.success(`已下架「${p.name}」`, 4000, async () => {
      try {
        await adminApi.activatePlan(p.id)
        await load()
        toast.success('已恢复上架')
      } catch (e) {
        toast.error(e.message || '恢复失败')
      }
    })
    await load()
  } catch (e) {
    toast.error(e.message || '下架失败')
  }
}

const activate = async (p) => {
  try {
    await adminApi.activatePlan(p.id)
    toast.success('已上架')
    await load()
  } catch (e) {
    toast.error(e.message || '上架失败')
  }
}

// 删除套餐：软删除（隐藏、不可再购买），已购用户不受影响；
// 等所有用户都切换到其他套餐后，后台会自动彻底清除。
/**
 * @param {{ id: number, name: string }} p
 * @returns {Promise<void>}
 */
const removePlan = async (p) => {
  if (!confirm(`删除套餐「${p.name}」？\n\n已购用户仍可正常使用；等所有用户都切换到其他套餐后，会自动从列表和数据库中清除。`)) return
  try {
    await adminApi.deletePlan(p.id)
    toast.success(`已删除「${p.name}」`)
    await load()
  } catch (e) {
    toast.error(e.message || '删除失败')
  }
}

onMounted(() => {
  load()
  loadRegions()
})
</script>

<template>
  <div class="pl">
    <div class="pl-head">
      <h1 class="ch-page-title">套餐</h1>
      <Button variant="primary" size="sm" @click="openCreate"><Icon name="plus" :size="16" /> 新建套餐</Button>
    </div>

    <Card :padding="false">
      <div class="pl-table-wrap">
        <table class="ch-table">
          <thead>
            <tr>
              <th>名称</th>
              <th>价格</th>
              <th>类型</th>
              <th>隔离组</th>
              <th>状态</th>
              <th>规则</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            <tr v-for="p in plans" :key="p.id">
              <td>{{ p.name }}</td>
              <td class="pl-price">{{ fmtPrice(p.price) }}</td>
              <td>
                <Badge :variant="p.type === 'period' ? 'vless' : 'trojan'">
                  {{ p.type === 'period' ? '周期' : '总量' }}
                </Badge>
              </td>
              <td class="pl-regions-cell" :title="grantsLabel(p)">{{ grantsLabel(p) }}</td>
              <td>
                <Badge :variant="p.is_active ? 'success' : 'warning'" dot>
                  {{ p.is_active ? '已上架' : '已下架' }}
                </Badge>
              </td>
              <td class="pl-rules">
                <template v-if="p.type === 'period'">
                  {{ p.months }}个月 / 月限 {{ fmtBytes(p.monthly_traffic) }} / 周期总量 {{ fmtBytes(p.period_traffic) }}
                </template>
                <template v-else>
                  总量 {{ fmtBytes(p.total_traffic) }} / 永久有效
                </template>
              </td>
              <td>
                <div class="ch-actions">
                  <Button variant="ghost" size="sm" @click="openEdit(p)"><Icon name="edit" :size="14" /></Button>
                  <Button v-if="p.is_active" variant="ghost" size="sm" title="下架" @click="deactivate(p)"><Icon name="eye-off" :size="14" /></Button>
                  <Button v-else variant="ghost" size="sm" title="上架" @click="activate(p)"><Icon name="refresh" :size="14" /></Button>
                  <Button variant="ghost" size="sm" title="删除" @click="removePlan(p)"><Icon name="trash" :size="14" /></Button>
                </div>
              </td>
            </tr>
            <tr v-if="loadError">
              <td colspan="7" class="ch-empty">
                加载失败：{{ loadError }}
                <Button variant="secondary" size="sm" @click="load">重试</Button>
              </td>
            </tr>
            <tr v-else-if="!plans.length">
              <td colspan="7" class="ch-empty">
                <Skeleton v-if="loading" :rows="5" height="32px" />
                <template v-else>暂无套餐</template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </Card>

    <Pagination
      :page="pagination.current_page"
      :last-page="pagination.last_page"
      :total="pagination.total"
      :loading="loading"
      @prev="prev"
      @next="next"
    />

    <Modal v-model="modalOpen" :title="editing ? '编辑套餐' : '新建套餐'" width="520px">
      <div class="ch-form">
        <label class="ch-field">
          <span>套餐名称</span>
          <Input v-model="form.name" placeholder="如：月度100G" />
        </label>
        <label class="ch-field">
          <span>价格（元，0 表示免费）</span>
          <Input v-model="form.price" type="number" mono placeholder="0" />
        </label>
        <label v-if="form.type === 'period' && !pureThird" class="ch-field">
          <span>重置流量价格（元，开启自助重置后必须大于 0）</span>
          <Input v-model="form.reset_price" type="number" mono placeholder="如 5" />
        </label>
        <label v-if="form.type === 'period' && !pureThird" class="pl-nodes-row">
          <input type="checkbox" v-model="form.reset_enabled" data-test="plan-reset-enabled" />
          <span>允许用户自助重置流量（关闭则用户端不显示按钮）</span>
        </label>
        <span
          v-if="form.type === 'period' && !pureThird && form.reset_enabled && !(Number(form.reset_price) > 0)"
          class="pl-warn"
        >
          已开启自助重置但价格没填，用户下单会被拒绝（「该套餐未设置重置价格」）。
        </span>
        <label class="ch-field">
          <span>类型</span>
          <Select v-model="form.type" :options="typeOptions" :disabled="!!editing || pureThird" />
          <span v-if="editing && !pureThird" class="pl-hint">类型不可修改</span>
          <span v-if="pureThird" class="pl-hint">纯第三方套餐锁定为周期（只计天数）</span>
        </label>

        <template v-if="form.type === 'period'">
          <label class="ch-field">
            <span>周期月数</span>
            <Input v-model="form.months" type="number" mono placeholder="3" />
          </label>
          <label v-if="!pureThird" class="ch-field">
            <span>每月流量上限（GB）</span>
            <Input v-model="form.monthly_traffic_gb" type="number" mono placeholder="100" />
          </label>
          <label v-if="!pureThird" class="ch-field">
            <span>周期总流量上限（GB）</span>
            <div class="pl-auto-value">{{ (Number(form.monthly_traffic_gb) || 0) * (Number(form.months) || 1) }} GB（自动计算）</div>
          </label>
        </template>

        <template v-else>
          <label class="ch-field">
            <span>总流量上限（GB）</span>
            <Input v-model="form.total_traffic_gb" type="number" mono placeholder="500" />
          </label>
        </template>

        <!-- 节点来源：本地节点开关 + 第三方线路（想加几条加几条） -->
        <div class="pl-nodes">
          <span class="pl-nodes-title">节点来源</span>
          <label class="pl-nodes-row">
            <input type="checkbox" v-model="form.include_local" />
            <span>本地节点（面板自有）</span>
          </label>
          <template v-if="thirdSubs.length">
            <p class="pl-sub-label">第三方线路（勾选即注入该套餐用户订阅，节点名对用户显示为地区+序号）</p>
            <label v-for="s in thirdSubs" :key="s.id" class="pl-nodes-row">
              <input
                type="checkbox"
                :value="s.id"
                v-model="form.third_ids"
              />
              <span>{{ s.name }}（{{ s.node_count ?? 0 }} 节点）</span>
            </label>
          </template>
          <p v-else class="pl-hint">
            <router-link :to="adminUrl('/upstream/third-party')" class="pl-link">去「上游 · 第三方」页</router-link> 接入线路后，可在此勾选进套餐。
          </p>
          <!-- 只有「本地 + 第三方 + 严格勾选」三样都没有时，订阅才真的空。
               关掉「本地节点」+ 勾严格组 = 纯严格组套餐，是合法卖法，不能报空。 -->
          <p v-if="!form.include_local && !form.third_ids.length && !hasAnyGrants" class="pl-warn">
            当前该套餐不含任何节点（本地、第三方、隔离组都没勾）——用户订阅将为空。
          </p>
          <p v-else-if="!form.include_local && !form.third_ids.length && hasAnyGrants" class="pl-hint">
            不含公共线路（裸机 / 普通组），只下发下面勾选的隔离组内容。
          </p>
        </div>

        <!-- 组级下发：严格组（隔离组）要在这里勾了才下发；默认组自动可用，不用勾 -->
        <div class="pl-regions" data-test="plan-grants">
          <span class="pl-nodes-title">隔离组（严格组）</span>
          <p class="pl-sub-label">
            严格勾选是附加项，和上面的「本地节点」互不影响：勾本地 + 勾组 = 合并下发；
            不勾本地 = 只卖勾选的组。勾「整组」= 该组全部机器都给；
            只想给其中某几台，就点「展开」只勾那几台（不用勾整组）。
          </p>
          <template v-if="strictRegions.length">
            <div v-for="r in strictRegions" :key="r.id" class="pl-grant-group">
              <div class="pl-grant-head">
                <label class="pl-nodes-row pl-grant-label">
                  <input
                    type="checkbox"
                    :checked="grantsRegionChecked(r.id)"
                    :data-test="`grant-region-${r.id}`"
                    @change="toggleGrantsRegion(r.id)"
                  />
                  <span class="pl-grant-name">{{ r.name }}</span>
                  <span class="pl-grant-badge">整组</span>
                </label>
                <button
                  type="button"
                  class="pl-grant-toggle"
                  :data-test="`grant-expand-${r.id}`"
                  :aria-expanded="!!grantsExpanded[r.id]"
                  @click="toggleExpandRegion(r.id)"
                >
                  {{ grantsExpanded[r.id] ? '收起' : '展开选单台 / 单端口' }}
                  <span class="pl-grant-caret" :class="{ 'is-open': !!grantsExpanded[r.id] }"></span>
                </button>
              </div>
              <div v-if="grantsExpanded[r.id]" class="pl-grant-body">
                <p v-if="grantsRegionChecked(r.id)" class="pl-hint" data-test="grant-allhint">
                  已勾「整组」= 该组全部机器都给，下面的单台 / 单端口勾选不再需要。
                </p>
                <label
                  v-for="n in strictRegionNodes[r.id] ?? []"
                  :key="n.id"
                  class="pl-grant-item"
                  :class="{ 'is-muted': grantsRegionChecked(r.id) }"
                >
                  <input
                    type="checkbox"
                    :checked="grantsRegionChecked(r.id) || grantsNodeChecked(n.id)"
                    :disabled="grantsRegionChecked(r.id)"
                    :data-test="`grant-node-${n.id}`"
                    @change="toggleGrantsNode(n.id)"
                  />
                  <span class="pl-grant-item-name">{{ n.name }}</span>
                  <span class="pl-grant-type">单台</span>
                </label>
                <!-- 端口：在「入站」页把「归属分组」选成本组即可，机器本身可以不在本组 -->
                <label
                  v-for="pt in strictRegionPorts[r.id] ?? []"
                  :key="`p${pt.id}`"
                  class="pl-grant-item"
                  :class="{ 'is-muted': grantsRegionChecked(r.id) }"
                  :title="`${pt.node_name} · ${pt.tag}`"
                >
                  <input
                    type="checkbox"
                    :checked="grantsRegionChecked(r.id) || grantsPortChecked(pt.id)"
                    :disabled="grantsRegionChecked(r.id)"
                    :data-test="`grant-port-${pt.id}`"
                    @change="toggleGrantsPort(pt.id)"
                  />
                  <span class="pl-grant-item-name">{{ pt.node_name }}</span>
                  <span class="pl-grant-port">:{{ pt.port }}</span>
                  <span class="pl-grant-type">单端口 · {{ pt.protocol }}<template v-if="!pt.enabled"> · 已停用</template></span>
                </label>
                <p
                  v-if="(strictRegionNodes[r.id] ?? []).length === 0 && (strictRegionPorts[r.id] ?? []).length === 0"
                  class="pl-hint"
                >
                  该组还没有机器、也没有端口。去
                  <router-link :to="adminUrl('/regions')" class="pl-link">「地区」页</router-link>
                  加机器，或在「入站」页把某个入站的「归属分组」选成本组。
                </p>
              </div>
            </div>
          </template>
          <p v-else class="pl-hint">
            还没有严格组。去
            <router-link :to="adminUrl('/regions')" class="pl-link">「地区」页</router-link>
            给某个地区打开「严格」开关，它就会出现在这里。
          </p>
        </div>
      </div>
      <template #footer>
        <Button variant="secondary" size="sm" @click="modalOpen = false">取消</Button>
        <Button variant="primary" size="sm" :disabled="saving" :success="saved" @click="save">{{ saving ? '保存中...' : '保存' }}</Button>
      </template>
    </Modal>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Plans.css"></style>
