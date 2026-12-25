<script setup>
/**
 * 入站表单字段区：协议/端口/传输/安全层/地址族/tag/备注 + 传输层细节（tcp / ws /
 * httpupgrade / xhttp）。协议专属字段各自成组件，渲染顺序与拆分前完全一致：
 *   Reality → 传输细节 → TLS 证书 → HY2 → SS/代理/Tunnel/WG/嗅探
 *
 * form 是上下文里的表单对象，直接写它的字段（与拆分前同一份响应式数据）。
 */
import { computed } from 'vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'
import Select from '@/components/ui/Select.vue'
import { CLIENT_OPTIONS, isPublicGroup, normalizeTargets, targetsLabel } from '@/composables/clientMatrix'
import { INBOUND_PRESETS, isPresetActive, applyInboundPreset } from '@/composables/inboundPresets'
import { useInboundCtx, writable } from './formContext'
import InboundRealityFields from './InboundRealityFields.vue'
import InboundVlessEncFields from './InboundVlessEncFields.vue'
import InboundTlsFields from './InboundTlsFields.vue'
import InboundHyFields from './InboundHyFields.vue'
import InboundProtoFields from './InboundProtoFields.vue'

const {
  form,
  editing,
  customAddress,
  listenOptions,
  listenFamily,
  hideTransport,
  hideSecurity,
  isSs,
  networkOptions,
  securityOptions,
  isWs,
  isXhttp,
  isHttpupgrade,
  clientTargets,
  clientTargetsHint,
  realityWarning,
  showSecuritySelect,
  securityFixedNote,
  protocolOptionsFiltered,
  // 从其他服务器导入（新建时多选批量建）
  importOpen,
  importNodeId,
  importSelectedIds,
  importNodeOptions,
  importInboundOptions,
  importLoading,
  importBusy,
  toggleImport,
  importFrom,
} = useInboundCtx()

const listenFamilyModel = writable(listenFamily)
const importNodeIdModel = writable(importNodeId)
const importSelectedModel = writable(importSelectedIds)

const tcpHeaderOptions = [
  { label: '无', value: 'none' },
  { label: 'HTTP 伪装', value: 'http' },
]

// 客户端 chip：点一下加入 / 移出目标集合。全部取消 = 公共组（三家都发）。
const toggleClient = (value) => {
  const cur = normalizeTargets(clientTargets.value)
  const next = cur.includes(value) ? cur.filter((v) => v !== value) : [...cur, value]
  clientTargets.value = next
}

// 一键「公共组」：清空目标 = 三个客户端都发。
const selectPublicGroup = () => { clientTargets.value = [] }

// 模板（常用模板区）：点了只改协议/传输/安全层 + 预设给的传输默认值，
// 端口 / tag / 证书 / 密钥都保留 —— 表单本身不重写，仍走原有的联动与校验。
const applyPreset = (preset) => {
  applyInboundPreset(form.value, preset)
}

// 哪张模板是「当前状态」：只有唯一命中时才高亮；协议/传输组合落在两张模板之间
// （例如手改过传输）或没有任何模板覆盖时整排都不亮 —— 不然高亮会说谎。
const currentPresetKey = computed(() => {
  const matched = INBOUND_PRESETS.filter((p) => isPresetActive(form.value, p))
  return matched.length === 1 ? matched[0].key : ''
})
</script>

<template>
  <div class="ch-form">
<!-- ── 从其他服务器导入（仅新建）：均衡组要求组内配置一致，多选源入站原样搬过来。
     对外地址 / 客户端连接端口不复制（CDN、IPv6 按新服务器自己填），其余全带。 ── -->
<div v-if="!editing" class="an-import">
  <Button variant="ghost" size="sm" :disabled="importBusy" @click="toggleImport">
    {{ importOpen ? '收起导入' : '从其他服务器导入' }}
  </Button>
  <div v-if="importOpen" class="an-import-body">
    <label class="an-field">
      <span>源服务器</span>
      <Select v-model="importNodeIdModel" :options="importNodeOptions" :disabled="importBusy" />
    </label>
    <label v-if="importNodeIdModel" class="an-field">
      <span>要导入的入站（可多选）{{ importLoading ? ' · 读取中…' : '' }}</span>
      <MultiSelect
        v-model="importSelectedModel"
        :options="importInboundOptions"
        :disabled="importBusy || importLoading"
      />
    </label>
    <div class="an-import-actions">
      <Button
        variant="secondary"
        size="sm"
        :loading="importBusy"
        :disabled="!importSelectedModel.length || importBusy"
        @click="importFrom"
      >
        导入{{ importSelectedModel.length ? ` ${importSelectedModel.length} 条` : '' }}
      </Button>
    </div>
    <p class="an-hint">
      端口 / SNI / Reality 密钥 / QUIC / 跳跃区间 / 客户端目标原样复制；
      对外地址与客户端连接端口不复制，按新服务器自己填。逐条创建，单条失败不影响其余。
    </p>
  </div>
</div>
<!-- 下发客户端（issue #152）：表单第一段，必须先于协议。
     选完之后协议/传输下拉按交集收窄，非法组合从源头选不出来。 -->
<div class="an-section-title"><span>下发客户端</span></div>
<p class="an-hint">一个都不选 = <strong>公共组</strong>（三个客户端都发）</p>
<div class="an-client-chips">
  <button
    type="button"
    class="an-client-chip"
    :class="{ 'an-client-chip--on': isPublicGroup(clientTargets) }"
    @click="selectPublicGroup"
  >
    公共组（三家都发）
  </button>
  <button
    v-for="opt in CLIENT_OPTIONS"
    :key="opt.value"
    type="button"
    class="an-client-chip"
    :class="{ 'an-client-chip--on': clientTargets.includes(opt.value) }"
    @click="toggleClient(opt.value)"
  >
    {{ opt.label }}
  </button>
</div>
<p v-if="clientTargetsHint" class="an-hint an-hint--warn">{{ clientTargetsHint }}</p>
<!-- 常用模板（仅新建时）：点一下自动填协议/传输/安全层，剩下的照常手填。
     编辑已有入站不给模板 —— 免得一次误点把线上配置的协议层换掉。 -->
<template v-if="!editing">
  <div class="an-section-title"><span>常用模板</span></div>
  <div class="an-presets">
    <button
      v-for="preset in INBOUND_PRESETS"
      :key="preset.key"
      type="button"
      class="an-preset"
      :class="{ 'an-preset--on': currentPresetKey === preset.key }"
      :title="preset.description"
      @click="applyPreset(preset)"
    >
      <span class="an-preset-label">{{ preset.label }}</span>
      <span class="an-preset-desc">{{ preset.description }}</span>
    </button>
  </div>
</template>

<div class="an-grid">
  <label class="an-field">
    <span>协议</span>
    <Select v-model="form.protocol" :options="protocolOptionsFiltered" />
  </label>
  <label class="an-field">
    <span>端口</span>
    <Input v-model.number="form.port" type="number" placeholder="443" />
  </label>
</div>
<div v-if="!hideTransport || showSecuritySelect" class="an-grid">
  <label v-if="!hideTransport" class="an-field">
    <span>传输</span>
    <Select v-model="form.network" :options="networkOptions" />
  </label>
  <!-- 安全层只在「真的有得选」时出现：SS / HY2 / WG 的安全层是固定的，
       给一个只有一项的下拉是噪声，还容易让人以为可以改。 -->
  <label v-if="showSecuritySelect" class="an-field">
    <span>安全层</span>
    <Select v-model="form.security" :options="securityOptions" />
  </label>
</div>
<p v-if="securityFixedNote" class="an-hint">{{ securityFixedNote }}</p>
<p v-if="realityWarning" class="an-hint an-hint--warn">{{ realityWarning }}</p>
<label class="an-field">
  <span>地址族（入站绑定的协议栈）</span>
  <Select v-model="listenFamily" :options="listenOptions" />
</label>
<p class="an-hint">IPv6 用节点填的 IPv6 地址；自定义只换订阅里的地址，绑定不变（CDN 用）</p>
<template v-if="customAddress">
  <label class="an-field">
    <span>客户端连接地址（CDN 域名 / 另一个 IP）</span>
    <Input v-model="form.client_host" mono placeholder="如 cdn.example.com" />
  </label>
  <p class="an-hint">客户端连这个地址，回源连节点</p>
</template>
<label class="an-field">
  <span>对外端口（可选，留空 = 用上面的入站端口）</span>
  <Input v-model.number="form.client_port" type="number" placeholder="如 30001" />
</label>
<p class="an-hint">
  用于入口网关 / CDN 前置端口：订阅链接下发这个端口，节点侧仍监听上面的真实端口
</p>
<label class="an-field">
  <span>标识 tag（留空自动生成，同节点内唯一；仅字母/数字/下划线/连字符）</span>
  <Input v-model="form.tag" placeholder="如 vless-reality" />
</label>
<label class="an-field">
  <span>备注（可选，可中文；订阅节点名优先展示它）</span>
  <Input v-model="form.remark" placeholder="如：香港中转" />
</label>
    <InboundRealityFields />
    <InboundVlessEncFields />
<template v-if="form.network === 'tcp'">
  <div class="an-grid">
    <label class="an-field">
      <span>TCP Header 伪装</span>
      <Select v-model="form.tcp_header_type" :options="tcpHeaderOptions" />
    </label>
    <template v-if="form.tcp_header_type === 'http'">
      <label class="an-field">
        <span>伪装路径</span>
        <Input v-model="form.tcp_header_path" placeholder="/" />
      </label>
      <label class="an-field">
        <span>伪装 Host（可选）</span>
        <Input v-model="form.tcp_header_host" placeholder="如 www.bing.com" />
      </label>
    </template>
  </div>
</template>

<template v-if="isWs">
  <div class="an-grid">
    <label class="an-field">
      <span>WS 路径</span>
      <Input v-model="form.ws_path" placeholder="/" />
    </label>
    <label class="an-field">
      <span>WS Host（可选）</span>
      <Input v-model="form.ws_host" placeholder="留空不校验" />
    </label>
  </div>
</template>

<template v-if="isHttpupgrade">
  <div class="an-grid">
    <label class="an-field">
      <span>HTTPUpgrade 路径</span>
      <Input v-model="form.httpupgrade_path" placeholder="/" />
    </label>
    <label class="an-field">
      <span>HTTPUpgrade Host（可选）</span>
      <Input v-model="form.httpupgrade_host" placeholder="留空不校验" />
    </label>
  </div>
</template>

<template v-if="isXhttp">
  <div class="an-grid">
    <label class="an-field">
      <span>xhttp 路径</span>
      <Input v-model="form.xhttp_path" placeholder="/" />
    </label>
    <label class="an-field">
      <span>xhttp Host（可选）</span>
      <Input v-model="form.xhttp_host" placeholder="留空不校验" />
    </label>
    <label class="an-field">
      <span>xhttp 模式</span>
      <Input v-model="form.xhttp_mode" placeholder="auto / packet-up / stream-up / stream-one" />
    </label>
  </div>
  <p class="an-hint">xhttp 调优（留空 = 内核默认、不落库；勿填 1000000 / 30 等内核默认值会形成指纹）</p>
  <div class="an-grid">
    <label class="an-field">
      <span>Padding 字节</span>
      <Input v-model="form.xhttp_padding_bytes" placeholder="如 100-1000" />
    </label>
    <label class="an-field">
      <span>最大上传大小(字节)</span>
      <Input v-model="form.xhttp_sc_max_each_post_bytes" placeholder="留空 = 默认" />
    </label>
    <label class="an-field">
      <span>最大缓冲上传</span>
      <Input v-model="form.xhttp_sc_max_buffered_posts" type="number" placeholder="0 = 默认" />
    </label>
    <label class="an-field">
      <span>最小上传间隔 (ms)</span>
      <Input v-model="form.xhttp_sc_min_posts_interval_ms" placeholder="如 50-150" />
    </label>
    <label class="an-field">
      <span>服务器最大头字节</span>
      <Input v-model="form.xhttp_server_max_header_bytes" type="number" placeholder="0 = 默认" />
    </label>
    <label class="an-field">
      <span>Stream-Up 服务端秒数</span>
      <Input v-model="form.xhttp_sc_stream_up_server_secs" placeholder="如 20-80" />
    </label>
    <label class="an-field">
      <span>上行 HTTP 方法</span>
      <Input v-model="form.xhttp_uplink_http_method" placeholder="POST / PUT / GET" />
    </label>
  </div>
  <div class="an-grid">
    <label class="ch-check-row">
      <input v-model="form.xhttp_no_sse_header" type="checkbox" />
      <span>noSSEHeader（禁用 SSE 头）</span>
    </label>
    <label class="ch-check-row">
      <input v-model="form.xhttp_padding_obfs_mode" type="checkbox" />
      <span>Padding 混淆模式</span>
    </label>
  </div>
  <template v-if="form.xhttp_padding_obfs_mode">
    <div class="an-grid">
      <label class="an-field">
        <span>Padding Key</span>
        <Input v-model="form.xhttp_padding_key" placeholder="x_padding" />
      </label>
      <label class="an-field">
        <span>Padding Header</span>
        <Input v-model="form.xhttp_padding_header" placeholder="X-Padding" />
      </label>
      <label class="an-field">
        <span>Padding Placement</span>
        <Input v-model="form.xhttp_padding_placement" placeholder="queryInHeader / header / cookie / query" />
      </label>
      <label class="an-field">
        <span>Padding Method</span>
        <Input v-model="form.xhttp_padding_method" placeholder="repeat-x / tokenish" />
      </label>
    </div>
  </template>
  <p class="an-hint">会话/序号伪装（留空 = 默认 path 放置）</p>
  <div class="an-grid">
    <label class="an-field">
      <span>sessionID 放置</span>
      <Input v-model="form.xhttp_session_id_placement" placeholder="path / header / cookie / query" />
    </label>
    <label class="an-field">
      <span>sessionID Key</span>
      <Input v-model="form.xhttp_session_id_key" placeholder="x_session" />
    </label>
    <label class="an-field">
      <span>sessionID Table</span>
      <Input v-model="form.xhttp_session_id_table" placeholder="Base62 / hex / 自定义字符集" />
    </label>
    <label class="an-field">
      <span>sessionID 长度</span>
      <Input v-model="form.xhttp_session_id_length" placeholder="如 8-16" />
    </label>
    <label class="an-field">
      <span>seq 放置</span>
      <Input v-model="form.xhttp_seq_placement" placeholder="path / header / cookie / query" />
    </label>
    <label class="an-field">
      <span>seq Key</span>
      <Input v-model="form.xhttp_seq_key" placeholder="x_seq" />
    </label>
    <label class="an-field">
      <span>uplinkData 放置</span>
      <Input v-model="form.xhttp_uplink_data_placement" placeholder="auto / body / header / cookie" />
    </label>
    <label class="an-field">
      <span>uplinkData Key</span>
      <Input v-model="form.xhttp_uplink_data_key" placeholder="x_data" />
    </label>
  </div>
  <label class="an-field">
    <span>请求头（每行一个，Key: Value）</span>
    <textarea v-model="form.xhttp_headers" class="an-textarea" rows="3" placeholder="X-Custom: value" />
  </label>
  <label class="ch-check-row">
    <input v-model="form.xhttp_xmux_enabled" type="checkbox" />
    <span>连接复用（XMUX）</span>
  </label>
  <div v-if="form.xhttp_xmux_enabled" class="an-grid">
    <label class="an-field">
      <span>maxConcurrency</span>
      <Input v-model="form.xhttp_xmux_max_concurrency" placeholder="16-32" />
    </label>
    <label class="an-field">
      <span>maxConnections</span>
      <Input v-model="form.xhttp_xmux_max_connections" placeholder="0（与 maxConcurrency 互斥）" />
    </label>
    <label class="an-field">
      <span>cMaxReuseTimes</span>
      <Input v-model="form.xhttp_xmux_c_max_reuse_times" placeholder="0" />
    </label>
    <label class="an-field">
      <span>hMaxRequestTimes</span>
      <Input v-model="form.xhttp_xmux_h_max_request_times" placeholder="600-900" />
    </label>
    <label class="an-field">
      <span>hMaxReusableSecs</span>
      <Input v-model="form.xhttp_xmux_h_max_reusable_secs" placeholder="1800-3000" />
    </label>
    <label class="an-field">
      <span>hKeepAlivePeriod</span>
      <Input v-model="form.xhttp_xmux_h_keep_alive_period" placeholder="0" />
    </label>
  </div>
</template>
    <InboundTlsFields />
    <InboundHyFields />
    <InboundProtoFields />
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayInbounds.css"></style>
