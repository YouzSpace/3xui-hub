<script setup>
/**
 * TLS 证书组（security = tls）：serverName、节点证书签发、证书库引用与内联 PEM。
 *
 * 口径：HY2 只认证书库 id（不读 PEM），普通 TLS 入站两者都认（选了库条目就按引用走）。
 */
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
</script>

<template>
<template v-if="isTls">
  <label class="an-field">
    <span>TLS serverName</span>
    <Input v-model="form.tls_server_name" placeholder="your.domain.com" />
  </label>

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
