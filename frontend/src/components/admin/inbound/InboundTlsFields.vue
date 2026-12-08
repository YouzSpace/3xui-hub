<script setup>
/**
 * TLS 证书组（security = tls）：serverName、TLS 参数（版本/ALPN/开关）、
 * 节点证书签发、证书库引用与内联 PEM、高级 TLS 折叠区。
 *
 * 口径：HY2 只认证书库 id（不读 PEM），普通 TLS 入站两者都认（选了库条目就按引用走）。
 * TLS 参数对齐 3x-ui TlsStreamSettingsSchema：表单协商自动填充（默认 1.2/1.3/[h2,http/1.1]），
 * 保存时表单里有什么就落什么 —— 新建与编辑都是完整形态，所见即所得。
 */
import { ref } from 'vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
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

// TLS 版本下拉（内核合法枚举 1.0–1.3；默认 1.2–1.3 与 3x-ui 一致）
const tlsVersionOptions = [
  { label: 'TLS 1.0', value: '1.0' },
  { label: 'TLS 1.1', value: '1.1' },
  { label: 'TLS 1.2', value: '1.2' },
  { label: 'TLS 1.3', value: '1.3' },
]

// ALPN 选项（默认 h2）：http/1.1 已是淘汰协议（HTTP/2 于 2015 年标准化，主流客户端
// 全部优先 h2），不提供选择；h3 只在直连 QUIC 场景有意义，保留给高级用户。
// 用复选框组（与嗅探协议 destOverride 同款交互）—— 自定义 Select 不支持多选。
const tlsAlpnOptions = [
  { label: 'h2（HTTP/2，主流默认）', value: 'h2' },
  { label: 'h3（HTTP/3，直连 QUIC）', value: 'h3' },
]

// 高级 TLS 折叠区（默认收起：普通场景零干扰，与 REALITY 表单的 .an-adv 同款交互）。
// 只收真正有意义的项：ECH / pinned / vcn / masterKeyLog / cipherSuites 对「入站」
// 基本无用或属于高级调试，按用户决定隐藏不显示；curvePreferences 留内核默认即可，
// 也不显示 —— 高级区保留客户端指纹与 ECH 配置两个订阅链接会带走的字段。
const advOpenModel = ref(false)

// 客户端 uTLS 指纹（进订阅链接 fp；与 REALITY 表单同一全集）
const tlsFingerprintOptions = [
  { label: '不指定（链接不带 fp）', value: '' },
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
</script>

<template>
<template v-if="isTls">
  <label class="an-field">
    <span>TLS serverName</span>
    <Input v-model="form.tls_server_name" placeholder="your.domain.com" />
  </label>

  <!-- TLS 参数：表单已自动填充默认值，保存即落库（所见即所得）。HY2 不显示 ——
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
      <span>ALPN（客户端按选中的协议协商；默认 h2 + http/1.1）</span>
      <div class="an-sniff-opts">
        <label v-for="d in tlsAlpnOptions" :key="d.value">
          <input type="checkbox" :value="d.value" v-model="form.tls_alpn" />
          {{ d.label }}
        </label>
      </div>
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
    <p class="an-hint">
      版本与 ALPN 已按主流默认填好，一般不用改；改动前确认客户端都支持。
    </p>

    <div class="an-adv">
      <button type="button" class="an-adv-toggle" @click="advOpenModel = !advOpenModel">
        <Icon :name="advOpenModel ? 'chevron-down' : 'chevron-right'" :size="14" />
        高级 TLS（客户端指纹 / ECH）
      </button>
      <div v-if="advOpenModel" class="an-adv-body">
        <label class="an-field">
          <span>客户端 uTLS 指纹（订阅链接 fp 参数）</span>
          <Select v-model="form.tls_fingerprint" :options="tlsFingerprintOptions" />
        </label>
        <p class="an-hint">
          内核 ≥ 26.9.8 时指纹必须支持 ML-KEM（chrome / firefox / edge / random 等）；
          旧指纹（ios / 360 / qq）会握手失败。旧版 allowInsecure 已被内核移除，
          客户端校验改用 verifyPeerCertByName（仅出站生效）。
        </p>
        <label class="an-field">
          <span>ECH 配置列表（客户端动态查询格式 domain+DoH URL，会随链接下发）</span>
          <Input v-model="form.tls_ech_config_list" placeholder="cloudflare-ech.com+https://dns.alidns.com/dns-query" />
        </label>
        <p class="an-hint">密码套件 / curvePreferences / masterKeyLog 等调试项走内核默认，此处不展示。</p>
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
      Token 只需 Zone → DNS → Edit 权限；填一次后保存在面板里，以后留空自动复用。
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
