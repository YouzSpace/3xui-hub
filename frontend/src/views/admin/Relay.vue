<script setup>
/**
 * 中转：对齐 FLYX 的「中转 · 线路」页 —— 把「入口节点 → 线路 → 落地地址」画出来。
 *
 * 三种视角看同一份数据（顶部切换，选择记 localStorage）：
 *   - 链路流：一条规则一行，按 入口 / 线路 / 落地 三段铺开；
 *   - 按入口：按入口节点分组，看每台入口机承接了哪些转发；
 *   - 按落地：按落地地址分组，看每个落地被哪些入口连。
 * 另有：搜索（入口 / 线路 / 落地 / 端口）、排序、筛选（全部 / 异常或暂停 / 未中转节点）。
 *
 * 数据：GET /admin-api/relay/tunnels + /admin-api/relay/forwards + /admin-api/nodes。
 * 本页只读：增删改在「隧道」「转发」两页，这里点击链路只做跳转。
 * 延迟探测后端尚未提供：按钮存在，点击提示「未实现」，不伪造任何延迟数字。
 */
import { ref, computed, watch, onMounted } from 'vue'
import { useRouter } from 'vue-router'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import { relayApi } from '@/api/relay'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import RelayViewSwitch from '@/components/admin/relay/RelayViewSwitch.vue'
// 隧道 / 规则两个 tab 直接复用已完成的两个页面（embedded 模式隐藏它们的页面标题）。
import TunnelPanel from '@/views/admin/Tunnel.vue'
import ForwardPanel from '@/views/admin/Forward.vue'
import RelayFilterBar from '@/components/admin/relay/RelayFilterBar.vue'
import RelayLineItem from '@/components/admin/relay/RelayLineItem.vue'
import RelayGroupCard from '@/components/admin/relay/RelayGroupCard.vue'
import {
  buildRelayLines,
  groupLines,
  lineMatches,
  sortLines,
  summarize,
  unrelayedNodes,
} from '@/components/admin/relay/relayLines'

const toast = useToast()
const router = useRouter()

/* ── 视角 / 排序的持久化（隐私模式下 localStorage 可能抛错，读不到就用默认值） ── */

const readPref = (key, allowed, fallback) => {
  try {
    const v = localStorage.getItem(key)
    return allowed.includes(v) ? v : fallback
  } catch {
    return fallback
  }
}
const writePref = (key, value) => {
  try {
    localStorage.setItem(key, value)
  } catch {
    /* 存不了只丢掉「记住上次选择」 */
  }
}

const VIEW_KEY = 'relay-lines-view-mode'
const VIEW_MODES = ['flow', 'byEntry', 'byLanding']
const viewMode = ref(readPref(VIEW_KEY, VIEW_MODES, 'flow'))

// ── 顶层 tab（对齐 FLYX 的「中转」页：线路 / 隧道 / 规则 / 质量）──
// 之前把这三块拆成了三个导航项，是理解错了 FLYX 的信息架构：
// 它的「中转」是一个页面 + 四个 tab，隧道和规则是这里的子视图。
const TAB_KEY = 'relay-active-tab'
const TABS = [
  { key: 'lines', label: '线路' },
  { key: 'tunnel', label: '隧道' },
  { key: 'forward', label: '规则' },
  { key: 'quality', label: '质量' },
]
const TAB_KEYS = TABS.map((t) => t.key)
// 支持 ?tab=tunnel 直达（旧菜单/收藏夹里可能还是老链接）
const initialTab = (() => {
  try {
    const q = new URLSearchParams(window.location.search).get('tab')
    if (q && TAB_KEYS.includes(q)) return q
  } catch {
    /* 非浏览器环境（测试）走默认值 */
  }
  return readPref(TAB_KEY, TAB_KEYS, 'lines')
})()
const activeTab = ref(initialTab)
watch(activeTab, (v) => writePref(TAB_KEY, v))
watch(viewMode, (v) => writePref(VIEW_KEY, v))

const SORT_KEY = 'relay-lines-sort-mode'
const SORT_MODES = ['default', 'latency_asc', 'name_asc']
const sortMode = ref(readPref(SORT_KEY, SORT_MODES, 'default'))
watch(sortMode, (v) => writePref(SORT_KEY, v))

const filterMode = ref('all') // all / broken / unrelayed
const search = ref('')

const sortOptions = [
  { label: '默认排序', value: 'default' },
  { label: '延迟最低', value: 'latency_asc' },
  { label: '按落地名称', value: 'name_asc' },
]

/* ── 数据 ──────────────────────────────────────────────────────── */

const tunnels = ref([])
const forwards = ref([])
const nodes = ref([])
// 节点列表是否拿到：拉失败时不能把「未知」当成「一台都没有」，否则有链路也会被空状态盖住
const nodesKnown = ref(true)
const loading = ref(true)
const loadError = ref('')

const nodeById = computed(() => new Map(nodes.value.map((n) => [n.id, n])))

/** 节点列表拉失败不阻塞链路（名称退回「节点 #id」），只留一条提示。 */
const loadAll = async () => {
  loading.value = true
  loadError.value = ''
  try {
    const [tunnelRes, forwardRes, nodeRes] = await Promise.all([
      relayApi.listTunnels(),
      relayApi.listForwards(),
      adminApi.listNodes({ all: 1 }).catch(() => null),
    ])
    tunnels.value = Array.isArray(tunnelRes) ? tunnelRes : []
    forwards.value = Array.isArray(forwardRes) ? forwardRes : []
    nodes.value = Array.isArray(nodeRes) ? nodeRes : []
    nodesKnown.value = Array.isArray(nodeRes)
    if (nodeRes === null) loadError.value = '节点列表加载失败：入口节点名会显示为编号，其余数据不受影响。'
  } catch (e) {
    tunnels.value = []
    forwards.value = []
    nodes.value = []
    nodesKnown.value = false
    loadError.value = e?.message || '加载失败'
  } finally {
    loading.value = false
  }
}

onMounted(loadAll)

/* ── 派生数据 ──────────────────────────────────────────────────── */

const allLines = computed(() => buildRelayLines(tunnels.value, forwards.value, nodeById.value))

const unrelayed = computed(() => unrelayedNodes(nodes.value, forwards.value))

const summary = computed(() => summarize(allLines.value, unrelayed.value))

const filteredLines = computed(() => {
  let list = allLines.value
  if (filterMode.value === 'broken') list = list.filter((l) => l.issue)
  if (search.value.trim()) list = list.filter((l) => lineMatches(l, search.value))
  return sortLines(list, sortMode.value)
})

const filteredUnrelayed = computed(() => {
  const q = search.value.trim().toLowerCase()
  if (!q) return unrelayed.value
  return unrelayed.value.filter((n) =>
    [n.name, n.host, n.host_v6, n.region_name].filter(Boolean).join(' ').toLowerCase().includes(q),
  )
})

const grouped = computed(() =>
  groupLines(filteredLines.value, viewMode.value === 'byEntry' ? 'byEntry' : 'byLanding'),
)

/**
 * 「未中转节点」视图只在显式切到该筛选时展示。
 * 一条规则都没有时不自动切过来 —— 那种情况更该先引导去「隧道」「转发」
 * （未中转节点仍可从筛选条上的胶囊点进去）。
 */
const showUnrelayedView = computed(() => filterMode.value === 'unrelayed')

const hasLines = computed(() => allLines.value.length > 0)

/* ── 交互 ─────────────────────────────────────────────────────── */

const reload = () => loadAll()

/** 延迟探测后端未实现：按钮留着，点了只提示，不写任何假数字。 */
const probe = () => {
  toast.info('延迟探测需要后端支持（未实现）')
}

const probeAll = () => {
  if (!hasLines.value) return
  toast.info('延迟探测需要后端支持（未实现）')
}

/** 点链路去「转发」页：规则增删改在那里，本页只读。 */
const openLine = (line) => {
  if (!line?.forward) return
  router.push({ path: '/admin/forward', query: { forward: String(line.forward.id) } })
}

const openUnrelayed = (node) => {
  router.push({ path: '/admin/forward', query: { node: String(node.id) } })
}

const goTunnel = () => router.push({ path: '/admin/tunnel' })
const goForward = () => router.push({ path: '/admin/forward' })
</script>

<template>
  <div class="rl-page">
    <div class="rl-head">
      <div>
        <h1 class="ch-page-title">中转</h1>
        <p class="ch-desc">
          让客户端先连中转、再到节点：一眼看清「入口节点 → 线路 → 落地地址」的连接关系。
        </p>
      </div>
      <div class="rl-head-actions">
        <Button variant="ghost" size="sm" :loading="loading" @click="reload">
          <Icon name="refresh" :size="16" /> 刷新
        </Button>
        <Button variant="ghost" size="sm" :disabled="!hasLines" @click="probeAll">
          <Icon name="activity" :size="16" /> 测延迟
        </Button>
      </div>
    </div>

    <!-- 四个 tab：线路（链路总览）/ 隧道（线路配置）/ 规则（转发规则）/ 质量（线路质量） -->
    <div class="rl-tabs" role="tablist" aria-label="中转视图">
      <button
        v-for="t in TABS"
        :key="t.key"
        type="button"
        role="tab"
        class="rl-tab"
        :class="{ 'is-active': activeTab === t.key }"
        :aria-selected="activeTab === t.key"
        :data-test="`relay-tab-${t.key}`"
        @click="activeTab = t.key"
      >
        {{ t.label }}
      </button>
    </div>

    <!-- 隧道 / 规则：复用独立页面，embedded 隐藏它们的页面级标题 -->
    <TunnelPanel v-if="activeTab === 'tunnel'" embedded />
    <ForwardPanel v-else-if="activeTab === 'forward'" embedded />

    <!-- 质量：线路质量探测，后端还没有数据源，明确说明而不是画假曲线 -->
    <Card v-else-if="activeTab === 'quality'" class="rl-quality">
      <h2 class="rl-quality-title">线路质量</h2>
      <p class="rl-quality-desc">
        这里会展示每条线路的延迟、丢包和可用率趋势。后端还没有质量探测接口
        （需要在入口节点定时探测落地地址并把结果入库），所以暂时留空。
      </p>
      <p class="rl-quality-desc">现在能做的：在「线路」tab 里点「测延迟」查看链路是否连通。</p>
    </Card>

    <template v-else>
    <p v-if="loadError" class="rl-warn">{{ loadError }}</p>

    <!-- 工具栏：搜索 / 排序 / 三视角（未中转视图下只留搜索） -->
    <Card class="rl-toolbar-card">
      <div class="rl-toolbar">
        <div class="rl-search">
          <Icon name="search" :size="16" />
          <Input v-model="search" placeholder="搜索入口、线路、落地节点或端口" size="sm" aria-label="搜索中转链路" />
        </div>
        <template v-if="!showUnrelayedView">
          <Select
            v-model="sortMode"
            :options="sortOptions"
            size="sm"
            wrapper-class="rl-sort"
            aria-label="排序方式"
          />
          <RelayViewSwitch v-model="viewMode" />
        </template>
      </div>
    </Card>

    <RelayFilterBar
      v-if="hasLines || unrelayed.length > 0"
      v-model:value="filterMode"
      :summary="summary"
    />

    <div v-if="loading" class="ch-empty">加载中…</div>

    <!-- 一台节点都没有：先搭节点 -->
    <div v-else-if="nodesKnown && nodes.length === 0" class="rl-empty">
      <p class="rl-empty-title">还没有节点</p>
      <p class="rl-empty-text">先在「节点」里搭建或导入服务器，再回来对接中转。</p>
    </div>

    <!-- 未中转节点视图 -->
    <template v-else-if="showUnrelayedView">
      <div v-if="filteredUnrelayed.length === 0" class="rl-empty">
        <p class="rl-empty-title">{{ search.trim() ? '没有匹配的未中转节点' : '所有节点都已经配置了中转' }}</p>
        <p v-if="!search.trim()" class="rl-empty-text">继续在「转发」页给已有线路添加入口即可。</p>
      </div>
      <div v-else class="rl-unrelayed-grid">
        <button
          v-for="n in filteredUnrelayed"
          :key="n.id"
          type="button"
          class="rl-unrelayed"
          @click="openUnrelayed(n)"
        >
          <span class="rl-unrelayed-main">
            <span class="rl-unrelayed-name">{{ n.name }}</span>
            <span class="rl-unrelayed-host">{{ n.host || '—' }}<template v-if="n.region_name"> · {{ n.region_name }}</template></span>
          </span>
          <span class="rl-unrelayed-cta">去配置</span>
        </button>
      </div>
    </template>

    <!-- 一条链路都没有：引导去「隧道」「转发」 -->
    <div v-else-if="!hasLines" class="rl-empty">
      <p class="rl-empty-title">还没有配置中转</p>
      <p class="rl-empty-text">先去「隧道」建线路，再到「转发」加规则；有了规则这里会自动画出链路。</p>
      <div class="rl-empty-actions">
        <Button size="sm" variant="secondary" @click="goTunnel">
          <Icon name="activity" :size="14" /> 去「隧道」建线路
        </Button>
        <Button size="sm" variant="primary" @click="goForward">
          <Icon name="refresh" :size="14" /> 去「转发」加规则
        </Button>
      </div>
    </div>

    <!-- 没有匹配 -->
    <div v-else-if="filteredLines.length === 0" class="ch-empty">
      {{ search.trim() ? '没有匹配的中转链路，换个关键词或筛选条件试试' : '没有异常或暂停的链路' }}
    </div>

    <!-- 链路流 -->
    <div v-else-if="viewMode === 'flow'" class="rl-flow">
      <RelayLineItem
        v-for="line in filteredLines"
        :key="line.key"
        :line="line"
        variant="flow"
        @open="openLine"
        @probe="probe"
      />
    </div>

    <!-- 按入口 / 按落地 -->
    <div v-else class="rl-groups">
      <RelayGroupCard
        v-for="g in grouped"
        :key="g.key"
        :group="g"
        @open="openLine"
        @probe="probe"
      />
    </div>
    </template>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/Relay.css"></style>
