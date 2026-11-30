<script setup>
/**
 * 其它协议与全局开关：Shadowsocks、SOCKS5/HTTP 代理、Tunnel、WireGuard，
 * 以及嗅探（issue #39）与启用开关。
 */
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import { useInboundCtx } from './formContext'

const {
  form,
  editing,
  isSs,
  ssIs2022,
  isProxyProto,
  isSocks,
  isTunnel,
  isWg,
  regionChoices,
  staleRegionChoice,
  strictRegions,
} = useInboundCtx()

const ssMethodOptions = [
  { label: 'aes-256-gcm', value: 'aes-256-gcm' },
  { label: 'aes-128-gcm', value: 'aes-128-gcm' },
  { label: 'chacha20-poly1305', value: 'chacha20-poly1305' },
  { label: 'xchacha20-poly1305', value: 'xchacha20-poly1305' },
  { label: '2022-blake3-aes-256-gcm', value: '2022-blake3-aes-256-gcm' },
  { label: '2022-blake3-aes-128-gcm', value: '2022-blake3-aes-128-gcm' },
]

const sniffDestOptions = [
  { label: 'HTTP', value: 'http' },
  { label: 'TLS', value: 'tls' },
  { label: 'QUIC', value: 'quic' },
  { label: 'FakeDNS（需配合 FakeDNS 使用）', value: 'fakedns' },
]

const tunnelNetworkOptions = [
  { label: 'TCP + UDP（推荐）', value: 'tcp,udp' },
  { label: '仅 TCP', value: 'tcp' },
  { label: '仅 UDP', value: 'udp' },
]
</script>

<template>
<template v-if="isSs">
  <div class="an-grid">
    <label class="an-field">
      <span>加密方式</span>
      <Select v-model="form.ss_method" :options="ssMethodOptions" />
    </label>
    <label class="an-field">
      <span>密码{{ editing ? '（不改留空）' : '' }}</span>
      <Input
        v-model="form.ss_password"
        :type="ssIs2022 ? 'text' : 'password'"
        :mono="ssIs2022"
        :placeholder="ssIs2022 ? '留空自动生成（编辑时留空 = 不改）' : '连接凭据'"
      />
    </label>
  </div>
  <p v-if="ssIs2022" class="an-hint">
    留空自动生成（编辑时 = 沿用原值）。明文会出现在每个用户的订阅链接里，换 key 会让已发出的链接失效。
  </p>
</template>

<!-- socks / http：传统正向代理，一组账号密码（内核默认 noauth，面板强制认证） -->
<template v-if="isProxyProto">
  <div class="an-section-title"><span>{{ isSocks ? 'SOCKS5 代理账号' : 'HTTP 代理账号' }}</span></div>
  <div class="an-grid">
    <label class="an-field">
      <span>用户名</span>
      <Input v-model="form.auth_user" placeholder="如 proxyuser" />
    </label>
    <label class="an-field">
      <span>密码{{ editing ? '（不改留空）' : '' }}</span>
      <Input v-model="form.auth_pass" type="password" placeholder="连接凭据" />
    </label>
  </div>
  <p class="an-hint">
    这类入站不按用户下发、不计流量；要计费请用 VLESS / VMess / Trojan / HY2。
  </p>
</template>

<!-- tunnel（dokodemo-door）：固定目标转发 -->
<template v-if="isTunnel">
  <div class="an-section-title"><span>Tunnel 转发目标</span></div>
  <div class="an-grid">
    <label class="an-field">
      <span>目标地址</span>
      <Input v-model="form.tunnel_address" placeholder="如 127.0.0.1 或 1.1.1.1" />
    </label>
    <label class="an-field">
      <span>目标端口</span>
      <Input v-model.number="form.tunnel_port" type="number" placeholder="如 443" />
    </label>
  </div>
  <label class="an-field">
    <span>转发协议（L4 网络）</span>
    <Select v-model="form.tunnel_network" :options="tunnelNetworkOptions" />
  </label>
  <p class="an-hint">
    选「TCP + UDP」会同时占同端口的 TCP 与 UDP；面板不下发 tproxy / followRedirect，落地机侧要自己配转发。
  </p>
</template>

<!-- wireguard：服务端身份由面板生成，这里只填 MTU 与对端 -->
<template v-if="isWg">
  <div class="an-section-title"><span>WireGuard 参数</span></div>
  <div class="an-grid">
    <label class="an-field">
      <span>MTU</span>
      <Input v-model.number="form.wg_mtu" type="number" placeholder="1420" />
    </label>
    <label class="an-field">
      <span>服务端公钥（配客户端用，创建后生成）</span>
      <Input :model-value="editing?.wg_public_key || '创建后生成'" disabled />
    </label>
  </div>
  <label class="an-field">
    <span>对端公钥（每行一条：公钥 [允许IP,...]）</span>
    <textarea
      v-model="form.wg_peers"
      class="an-textarea"
      rows="4"
      placeholder="客户端 WireGuard 公钥 10.0.0.2/32"
    />
  </label>
  <p class="an-hint">
    固定 UDP、自带加密。对端列表留空也能起，但没人能连上。
  </p>
</template>

<!-- 归属分组（#入站级分组）：不选 = 跟随节点地区；选了 = 这个入站单独归到该严格组 -->
<label class="an-field">
  <span>归属分组</span>
  <Select v-model="form.region_id" :options="regionChoices" data-test="inbound-region" />
</label>
<!-- 历史数据：已归到默认组 → 下拉里没有这一项，单独提示必须改 -->
<p v-if="staleRegionChoice" class="an-hint an-hint--warn" data-test="inbound-region-stale">
  「{{ staleRegionChoice.name }}」不是严格组，不能只把单个入站划进去（默认组按整台均衡）。
  请改成「跟随节点」，或先到「地区」页把它设为严格组。
</p>
<!-- 一个严格组都没有：说明为什么下拉里只有「跟随节点」 -->
<p v-else-if="!strictRegions.length" class="an-hint" data-test="inbound-region-empty">
  还没有严格组。入站只能归进<strong>严格组</strong>（默认组按整台均衡，不掺单个端口）；
  想用这个功能，先去「地区」页把某个组设为严格组。
</p>
<p class="an-hint">
  只影响订阅里显示哪些入口，不影响用户与节点的分配。
</p>

<!-- 嗅探（issue #39）：默认对齐现状；不改则行为无感 -->
<label class="ch-check-row">
  <input v-model="form.sniffing_enabled" type="checkbox" />
  <span>嗅探（识别 HTTP/TLS/QUIC 流量，用于路由匹配与回源改写）</span>
</label>
<template v-if="form.sniffing_enabled">
  <div class="an-field">
    <span>嗅探协议（destOverride）</span>
    <div class="an-sniff-opts">
      <label v-for="d in sniffDestOptions" :key="d.value">
        <input type="checkbox" :value="d.value" v-model="form.sniffing_dest" />
        {{ d.label }}
      </label>
    </div>
  </div>
  <label class="ch-check-row">
    <input v-model="form.sniffing_route_only" type="checkbox" />
    <span>仅用于路由（routeOnly）——嗅探结果不改写回源地址</span>
  </label>
</template>
<label class="ch-check-row">
  <input v-model="form.enabled" type="checkbox" />
  <span>启用（停用后从节点配置中移除）</span>
</label>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayInbounds.css"></style>
