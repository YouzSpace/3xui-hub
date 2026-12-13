<script setup>
/**
 * TLS 证书组（security = tls）：serverName、TLS 参数（版本/ALPN/开关/高级）、
 * 节点证书签发、证书库引用与内联 PEM。
 *
 * 口径：HY2 只认证书库 id（不读 PEM），普通 TLS 入站两者都认（选了库条目就按引用走）。
 * TLS 参数对齐 3x-ui TlsStreamSettingsSchema，但默认「跟随内核默认」：留空保存时不落键。
 */
import { ref } from 'vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'
import { useInboundCtx, writable } from './formContext'

const {
  form,
  editing,
  isTls,
  isHy,
  certificates,
  certSignDomain,
  certSignDomainIsIp,
  issuingCert,
  certIssueMethod,
  certIssueDNSToken,
  issueNodeCert,
  pemFilling,
  fillTlsPemFromLibrary,
  pemCertId,
  pemCertOptions,
  pemCertPlaceholder,
  pemPickable,
  certTargetHost,
} = useInboundCtx()

const pemCertIdModel = writable(pemCertId)

// 两种 ACME 验证方式：HTTP-01 要求节点 80 端口能被 Let's Encrypt 回连；
// DNS-01 走 Cloudflare API 加 TXT 记录，域名挂小黄云、80 端口被封都能签和续。
const certIssueMethodOptions = [
  { label: 'HTTP-01（80 端口验证）', value: 'http-01' },
  { label: 'DNS-01（Cloudflare，挂 CF 也能签）', value: 'dns-01' },
]

// TLS 版本下拉：首项空值 = 「跟随内核默认」（不落键），不是写死的 1.2/1.3。
const tlsVersionOptions = [
  { label: '跟随内核默认', value: '' },
  { label: 'TLS 1.0', value: '1.0' },
  { label: 'TLS 1.1', value: '1.1' },
  { label: 'TLS 1.2', value: '1.2' },
  { label: 'TLS 1.3', value: '1.3' },
]

// ALPN 多选（h3 / h2 / http / 1.1）：空 = 跟随内核默认（不落键），显式空数组 = 不限制。
const tlsAlpnOptions = [
  { label: 'h3（HTTP/3）', value: 'h3' },
  { label: 'h2（HTTP/2）', value: 'h2' },
  { label: 'http/1.1', value: 'http/1.1' },
]

// curvePreferences 多选（留空 = 内核默认偏好）。
const tlsCurveOptions = [
  { label: 'X25519', value: 'X25519' },
  { label: 'X25519MLKEM768', value: 'X25519MLKEM768' },
  { label: 'P-256', value: 'CurveP256' },
  { label: 'P-384', value: 'CurveP384' },
  { label: 'P-521', value: 'CurveP521' },
]

// 客户端 uTLS 指纹（进订阅链接 fp；与 REALITY 表单同一全集）
const tlsFingerprintOptions = [
  { label: '跟随内核默认', value: '' },
  { label: 'chrome', value: 'chrome' },
  { label: 'firefox', value: 'firefox' },
  { label: 'safari', value: 'safari' },
  { label: 'ios', value: 'ios' },
  { label: 'android', value: 'android' },
  { label: 'edge', value: 'edge' },
  { label: '360', value: '360' },
  { label: 'qq', value: 'qq' },
  { label: 'random', value: 'random' },
  { label: 'randomized', value: 'randomized' },
  { label: 'randomizednoalpn', value: 'randomizednoalpn' },
  { label: 'unsafe', value: 'unsafe' },
]

// 高级 TLS 折叠区（默认收起：普通场景零干扰，与 REALITY 表单的 .an-adv 同款交互）。
const advOpenModel = ref(false)
</script>

<template>
<template v-if="isTls">
  <label class="an-field">
    <span>TLS serverName</span>
    <Input v-model="form.tls_server_name" placeholder="your.domain.com" />
  </label>

  <!-- TLS 参数：留空 = 跟随内核默认（保存时不落键）。HY2 不显示 ——
       它的 tlsSettings 由后端 buildHysteriaStream 专门构造，这里显示会误导。 -->
  <template v-if="!isHy">
    <div class="an-grid">
      <label class="an-field">
        <span>最低 TLS 版本</span>
        <Select v-model="form.tls_min_version" :options="tlsVersionOptions" />
      </label>
      <label class="an-field">
        <span>最高 TLS 版本</span>
        <Select v-model="form.tls_max_version" :options="tlsVersionOptions" />
      </label>
    </div>
    <label class="an-field">
      <span>ALPN 协议（可多选；不选 = 跟随内核默认）</span>
      <MultiSelect v-model="form.tls_alpn" :options="tlsAlpnOptions" placeholder="跟随内核默认" />
    </label>
    <div class="an-grid">
      <label class="ch-check-row">
        <input v-model="form.tls_reject_unknown_sni" type="checkbox" />
        <span>拒绝 SNI 不匹配的握手（rejectUnknownSni）</span>
      </label>
      <label class="ch-check-row">
        <input v-model="form.tls_session_resumption" type="checkbox" />
        <span>允许会话恢复（enableSessionResumption）</span>
      </label>
    </div>

    <div class="an-adv">
      <button type="button" class="an-adv-toggle" @click="advOpenModel = !advOpenModel">
        <Icon :name="advOpenModel ? 'chevron-down' : 'chevron-right'" :size="14" />
        高级 TLS（指纹 / ECH / 密码套件 / 曲线 / 证书固定）
      </button>
      <div v-if="advOpenModel" class="an-adv-body">
        <div class="an-grid">
          <label class="an-field">
            <span>客户端 uTLS 指纹（订阅链接 fp 参数）</span>
            <Select v-model="form.tls_fingerprint" :options="tlsFingerprintOptions" />
          </label>
          <label class="an-field">
            <span>固定对端证书 SHA-256（64 位 hex，逗号分隔）</span>
            <Input v-model="form.tls_pinned_peer_cert_sha256" placeholder="十六进制哈希，逗号分隔" />
          </label>
        </div>
        <label class="an-field">
          <span>ECH 配置列表（客户端动态查询格式 domain+DoH URL，会随链接下发）</span>
          <Input v-model="form.tls_ech_config_list" placeholder="cloudflare-ech.com+https://dns.alidns.com/dns-query" />
        </label>
        <label class="an-field">
          <span>ECH 服务端密钥（echServerKeys，仅直连场景）</span>
          <Input v-model="form.tls_ech_server_keys" placeholder="留空 = 跟随内核默认" />
        </label>
        <div class="an-grid">
          <label class="an-field">
            <span>密码套件（cipherSuites，空格分隔）</span>
            <Input v-model="form.tls_cipher_suites" placeholder="留空 = 跟随内核默认" />
          </label>
          <label class="an-field">
            <span>密钥交换曲线（curvePreferences）</span>
            <MultiSelect v-model="form.tls_curve_preferences" :options="tlsCurveOptions" placeholder="跟随内核默认" />
          </label>
        </div>
        <div class="an-grid">
          <label class="an-field">
            <span>按名称验证对端证书（verifyPeerCertByName）</span>
            <Input v-model="form.tls_verify_peer_cert_by_name" placeholder="留空 = 不启用" />
          </label>
          <label class="an-field">
            <span>Master key log（masterKeyLog，调试用）</span>
            <Input v-model="form.tls_master_key_log" placeholder="留空 = 不启用" />
          </label>
        </div>
        <label class="ch-check-row">
          <input v-model="form.tls_disable_system_root" type="checkbox" />
          <span>禁用系统根证书（disableSystemRoot，仅信任自带 CA 时勾）</span>
        </label>
        <p class="an-hint">
          以上留空 / 不勾 = 不落键，走内核默认；内核 ≥ 26.9.8 时指纹必须支持 ML-KEM
          （chrome / firefox / edge / random 等），旧指纹（ios / 360 / qq）会握手失败。
        </p>
      </div>
    </div>
  </template>

  <!-- 远程签发：面板给裸内核节点下发 cert_issue，节点侧跑 acme.sh（HTTP-01），
       成功后后端把 PEM 写进证书库。签发域名跟上面的 serverName 走（证书必须覆盖客户端
       握手用的 SNI），只有 serverName 留空才回落节点 host；签完自动选到下方（HY2）
       或回填两个框（TLS）。 -->
  <div class="an-section-title">
    <span>节点证书签发</span>
    <span class="an-section-actions">
      <Button
        size="sm"
        variant="secondary"
        :disabled="!certSignDomain || certSignDomainIsIp || issuingCert"
        :loading="issuingCert"
        @click="issueNodeCert"
      >
        <Icon name="shield" :size="14" /> 签发证书
      </Button>
    </span>
  </div>
  <label class="an-field">
    <span>签发方式</span>
    <Select v-model="certIssueMethod" :options="certIssueMethodOptions" />
  </label>
  <template v-if="certIssueMethod === 'dns-01'">
    <label class="an-field">
      <span>Cloudflare API Token</span>
      <Input v-model="certIssueDNSToken" placeholder="留空则复用上次保存的 token" />
    </label>
    <p class="an-hint">
      DNS-01 在 Cloudflare 加 TXT 记录验证：不开 80 端口、域名挂小黄云也能签发和续期。
      Token 只需本域名所在 Zone 的 DNS → Edit 权限（不要用账号级全局 Token）；按证书加密保存，同名证书续签时留空自动复用。
    </p>
  </template>
  <p v-else class="an-hint">
    域名要能解析到本节点、80 端口可从公网访问；签发要等几十秒，签好自动填进来。
    <template v-if="certSignDomainIsIp">当前填的是 IP，Let's Encrypt 不签 IP，请先把 serverName 改成域名。</template>
  </p>

  <!-- 证书 PEM 只对 TLS 入站（vless/trojan）有意义：后端 security==tls && protocol!=hysteria
       时才读 tls_certificate / tls_key。HY2 完全不读这两个框（只认 tlsCertId），
       显示出来会误导人以为必须手贴 → HY2 下一律隐藏。 -->
  <template v-if="!isHy">
    <div class="an-section-title">
      <span>证书与私钥</span>
      <span class="an-section-actions">
        <Button
          size="sm"
          variant="secondary"
          :disabled="!certificates.length || pemFilling"
          :loading="pemFilling"
          @click="fillTlsPemFromLibrary"
        >
          <Icon name="key" :size="14" /> 从证书库填充 PEM
        </Button>
      </span>
    </div>
    <label class="an-field">
      <span>证书库条目（引用证书库；选中后 PEM 可留空）</span>
      <Select v-model="pemCertIdModel" :options="pemCertOptions" :placeholder="pemCertPlaceholder" />
    </label>
    <p v-if="!pemPickable.length" class="an-hint">
      没有能用于 <code>{{ certTargetHost || '当前域名' }}</code> 的证书，先点上方「签发证书」。
    </p>
    <div class="an-grid">
      <label class="an-field">
        <span>证书 PEM{{ editing && editing.has_tls_cert ? '（不改留空）' : '（引用证书库时可留空）' }}</span>
        <textarea v-model="form.tls_certificate" class="an-textarea" rows="3" placeholder="-----BEGIN CERTIFICATE-----" />
      </label>
      <label class="an-field">
        <span>私钥 PEM{{ editing && editing.has_tls_cert ? '（不改留空）' : '（引用证书库时可留空）' }}</span>
        <textarea v-model="form.tls_key" class="an-textarea" rows="3" placeholder="-----BEGIN PRIVATE KEY-----" />
      </label>
    </div>
    <p class="an-hint">
      引用证书库可以自动续签；手贴 PEM 也会存进库并挂上引用。
    </p>
  </template>
  <p v-else class="an-hint">
    HY2 走证书库引用（不读内联 PEM）；serverName 填对后点「自动填充证书」。
  </p>
</template>
</template>

<style scoped src="@/assets/styles/pages/admin/XrayInbounds.css"></style>
