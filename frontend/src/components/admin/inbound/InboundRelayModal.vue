<script setup>
/**
 * 单节点配中转（对齐 FLYX 的 relay-modal）。
 *
 * 给某条入站挂一条转发规则：选中转线路（GET /admin-api/relay/tunnels）→
 * 填落地地址（入站所在服务器 host:port，预填可改）→ 填入口端口。
 * 提交走 POST /admin-api/relay/forwards。
 *
 * 已挂的规则：按落地地址反查 GET /admin-api/relay/forwards
 * （后端 relay_forwards 没有 inbound_id 字段，靠 remote_addr 匹配），
 * 支持删除 / 启停（PUT 改 status），与 FLYX 的「列表 + 新建」一致。
 *
 * 入口端口的节点必须手填：本仓库的 relay 下发（forward → agent relay_apply）
 * 还没打通，也就没有任何「线路入口节点」会自动出现在 GET /relay/tunnels 的
 * entry_nodes 里（它由已有规则的 ports 聚合）。所以这里用节点下拉手选，
 * 端口必填 —— 不把「留空让后端分配」写成能力，后端并不分配。
 */
import { computed, ref, watch } from 'vue'
import Button from '@/components/ui/Button.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Modal from '@/components/ui/Modal.vue'
import Select from '@/components/ui/Select.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  // 当前入站（节点页聚合行）
  inbound: { type: Object, default: null },
  // 它所在服务器（取 host，作为落地地址预填）
  node: { type: Object, default: null },
})

const emit = defineEmits(['update:modelValue', 'changed'])

const toast = useToast()

const open = computed({
  get: () => props.modelValue,
  set: (v) => emit('update:modelValue', v),
})

const loading = ref(false)
const loadError = ref('')
const tunnels = ref([])
const nodes = ref([])
const relays = ref([])
const busyId = ref(0)
const creating = ref(false)

/** host:port 里的 host 部分：IPv6 字面量要加方括号（2001:db8::1:443 不是合法 host:port）。 */
const hostPart = (host) => (host.includes(':') && !host.startsWith('[') ? `[${host}]` : host)

/** 落地地址预填：入站所在服务器 host + 入站端口。 */
const defaultRemoteAddr = computed(() => {
  const host = String(props.node?.host || '').trim()
  const port = Number(props.inbound?.port) || 0
  if (!host || !port) return ''
  return `${hostPart(host)}:${port}`
})

const form = ref({ tunnelId: '', nodeId: '', inPort: '', remoteAddr: '', name: '' })

const resetForm = () => {
  form.value = {
    tunnelId: '',
    nodeId: '',
    inPort: '',
    remoteAddr: defaultRemoteAddr.value,
    name: '',
  }
}

const tunnelOptions = computed(() => [
  { label: '请选择中转线路', value: '', disabled: true },
  ...tunnels.value.map((t) => ({
    label: `${t.name}${t.status === 0 ? '（已停用）' : ''}`,
    value: String(t.id),
    disabled: t.status === 0,
  })),
])

// 入口节点 = 所有服务器（含 3x-ui、非 xray 的机器）；名字后面带上 host 便于区分同名节点。
const nodeOptions = computed(() => [
  { label: '请选择入口节点', value: '', disabled: true },
  ...nodes.value.map((n) => ({
    label: n.host ? `${n.name}（${n.host}）` : n.name,
    value: String(n.id),
  })),
])

/** 线路详情里已有的入口节点名（提示用；这里是「已有规则的入口」，不是自动分配池）。 */
const selectedEntryNames = computed(() =>
  ((tunnels.value.find((t) => String(t.id) === form.value.tunnelId) || {}).entry_names || []).filter(Boolean),
)

async function load() {
  if (!props.inbound) return
  loading.value = true
  loadError.value = ''
  try {
    const [tunnelList, forwardList, nodeList] = await Promise.all([
      adminApi.listRelayTunnels(),
      adminApi.listRelayForwards(),
      adminApi.listNodes({ all: 1 }).catch(() => []),
    ])
    tunnels.value = Array.isArray(tunnelList) ? tunnelList : []
    nodes.value = (Array.isArray(nodeList) ? nodeList : []).filter(
      (n) => n?.id != null && n?.name,
    )
    // 已挂规则：remote_addr 命中「入站服务器 host:入站端口」的即在用这条中转落地。
    const target = String(defaultRemoteAddr.value)
    relays.value = (Array.isArray(forwardList) ? forwardList : []).filter(
      (f) => String(f.remote_addr || '').trim() === target,
    )
  } catch (e) {
    loadError.value = e.message || '加载中转数据失败'
    tunnels.value = []
    nodes.value = []
    relays.value = []
  } finally {
    loading.value = false
  }
}

watch(
  () => [props.modelValue, props.inbound?.id, props.inbound?.__nodeId],
  ([visible]) => {
    if (!visible) return
    resetForm()
    load()
  },
)

/** 新建规则：一条规则 = 一个入口节点 + 一个入口端口 → 落地地址。 */
const create = async () => {
  if (!props.inbound) return
  if (!form.value.tunnelId) {
    toast.error('请选择中转线路')
    return
  }
  if (!form.value.nodeId) {
    toast.error('请选择入口节点（客户端连的那台中转机）')
    return
  }
  const remoteAddr = String(form.value.remoteAddr || '').trim()
  if (!remoteAddr) {
    toast.error('请填写落地地址（host:port）')
    return
  }
  const portText = String(form.value.inPort || '').trim()
  const inPort = portText ? Number(portText) : 0
  if (!portText) {
    toast.error('请填写入口端口')
    return
  }
  if (!Number.isInteger(inPort) || inPort < 1 || inPort > 65535) {
    toast.error('入口端口必须在 1-65535 之间')
    return
  }

  const payload = {
    tunnel_id: Number(form.value.tunnelId),
    name: String(form.value.name || '').trim() || `${props.inbound.tag} 中转`,
    remote_addr: remoteAddr,
    strategy: 'fifo',
    status: 1,
    ports: [{ node_id: Number(form.value.nodeId), port: inPort, in_ip: '' }],
  }

  creating.value = true
  try {
    await adminApi.createRelayForward(payload)
    toast.success('已创建中转转发')
    emit('changed')
    resetForm()
    await load()
  } catch (e) {
    toast.error(e.message || '创建失败')
  } finally {
    creating.value = false
  }
}

const remove = async (relay) => {
  if (!confirm(`删除中转规则「${relay.name || relay.remote_addr}」？`)) return
  busyId.value = relay.id
  try {
    await adminApi.deleteRelayForward(relay.id)
    toast.success('已删除')
    emit('changed')
    await load()
  } catch (e) {
    toast.error(e.message || '删除失败')
  } finally {
    busyId.value = 0
  }
}

const toggleRelay = async (relay) => {
  busyId.value = relay.id
  const next = relay.status === 1 ? 0 : 1
  try {
    await adminApi.updateRelayForward(relay.id, { status: next })
    relay.status = next
    emit('changed')
  } catch (e) {
    toast.error(e.message || '操作失败')
  } finally {
    busyId.value = 0
  }
}

const entriesLabel = (relay) => {
  const ports = relay.ports || []
  if (!ports.length) return '未配置入口端口'
  // 已知端口所在节点名就带上（node_names 与 ports 一一对应；缺了只显示端口）
  const names = relay.node_names || []
  return ports
    .map((p, i) => `${names[i] || ''}${names[i] ? ' ' : ''}${p.in_ip || '入口'}:${p.port}`)
    .join('、')
}
</script>

<template>
<Modal v-model="open" :title="`中转 · ${inbound?.tag || ''}`" width="640px">
  <div class="ibm-panel">
    <p class="an-hint">
      给这条入站挂一条中转转发：客户端连<strong>入口节点的入口端口</strong>，流量经线路转发到下面的落地地址。
    </p>

    <p v-if="loadError" class="an-hop-error">{{ loadError }}</p>

    <!-- 已挂的中转 -->
    <div class="an-section-title"><span>已挂的中转</span></div>
    <p v-if="loading" class="an-hop-dim">加载中…</p>
    <p v-else-if="!relays.length" class="an-hop-dim">还没有给这条入站配置中转。</p>
    <div v-for="relay in relays" :key="relay.id" class="ibm-relay">
      <div class="ibm-relay-main">
        <div class="ibm-relay-title">
          <span class="ibm-relay-name">{{ relay.name || `规则 #${relay.id}` }}</span>
          <Badge :variant="relay.status === 1 ? 'success' : 'warning'" dot>
            {{ relay.status === 1 ? '启用' : '停用' }}
          </Badge>
          <Badge variant="info">{{ relay.tunnel_name || `线路 #${relay.tunnel_id}` }}</Badge>
        </div>
        <p class="ibm-relay-meta mono">{{ entriesLabel(relay) }} → {{ relay.remote_addr }}</p>
      </div>
      <div class="ch-actions">
        <Button
          size="sm"
          variant="secondary"
          :loading="busyId === relay.id"
          @click="toggleRelay(relay)"
        >
          {{ relay.status === 1 ? '停用' : '启用' }}
        </Button>
        <Button size="sm" variant="danger" :disabled="busyId === relay.id" @click="remove(relay)">
          <Icon name="trash" :size="14" /> 删除
        </Button>
      </div>
    </div>

    <!-- 新建中转 -->
    <div class="an-section-title"><span>添加中转</span></div>
    <p v-if="!loading && !tunnels.length" class="an-hop-error">
      还没有中转线路：请先在「隧道」页新建一条线路。
    </p>
    <p v-else-if="!loading && !nodes.length" class="an-hop-error">
      还没有可用的服务器：请先在「服务器」页添加一台作为中转入口的机器。
    </p>
    <div class="an-grid">
      <label class="an-field">
        <span>中转线路</span>
        <Select v-model="form.tunnelId" :options="tunnelOptions" />
      </label>
      <label class="an-field">
        <span>入口节点（客户端连的中转机）</span>
        <Select v-model="form.nodeId" :options="nodeOptions" />
      </label>
      <label class="an-field">
        <span>入口端口</span>
        <Input v-model="form.inPort" type="number" placeholder="如 20001" />
      </label>
      <label class="an-field">
        <span>落地地址（host:port）</span>
        <Input v-model="form.remoteAddr" mono :placeholder="defaultRemoteAddr || '如 1.2.3.4:443'" />
      </label>
      <label class="an-field">
        <span>规则名称（可选）</span>
        <Input v-model="form.name" :placeholder="`默认：${inbound?.tag || ''} 中转`" />
      </label>
    </div>
    <p v-if="selectedEntryNames.length" class="an-hint">
      这条线路已有规则的入口：{{ selectedEntryNames.join('、') }}
    </p>
    <p class="an-hint">
      客户端连<strong>入口节点的入口端口</strong>，流量经线路转发到落地地址。
      同一条入站要多台中转机做入口时，再建一条规则即可。
    </p>
    <p v-if="!defaultRemoteAddr" class="an-hint an-hint--warn">
      这条入站所在服务器没有填地址（host），落地地址需要手动填写。
    </p>

    <p v-if="inbound && !inbound.enabled" class="an-hint an-hint--warn">
      该入站当前已停用：内核不会监听它的端口，先启用入站再配中转。
    </p>
  </div>

  <template #footer>
    <Button variant="ghost" @click="open = false">关闭</Button>
    <Button
      variant="primary"
      :loading="creating"
      :disabled="!tunnels.length || loading"
      @click="create"
    >
      <Icon name="plus" :size="14" /> 创建中转
    </Button>
  </template>
</Modal>
</template>

<style scoped src="@/assets/styles/pages/admin/Inbounds.css"></style>
