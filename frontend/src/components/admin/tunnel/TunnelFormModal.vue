<script setup>
/**
 * 隧道（线路）新建 / 编辑弹窗。
 *
 * 字段与后端 RelayTunnelInput 一一对应（见 server/internal/handler/admin/relay_models.go）：
 * 名称 / 协议 / 引擎 / IP 偏好 / 探测目标 / 流量倍率 / 排序值 / 状态。
 * 弹窗只管「收表单 → 转发给页面」，真正调接口由页面负责（提交中状态、刷新列表都在页面侧）。
 */
import { ref, watch, computed } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import {
  PROTOCOL_OPTIONS,
  ENGINE_OPTIONS,
  IP_PREFERENCE_OPTIONS,
  validateTunnelForm,
  buildTunnelPayload,
} from './display'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  // 传入即为编辑（按 id 提交），null = 新建
  tunnel: { type: Object, default: null },
  saving: { type: Boolean, default: false },
})

const emit = defineEmits(['update:modelValue', 'submit'])

const isEdit = computed(() => !!props.tunnel)

/** 新建时的默认值：与后端 RelayTunnelCreate 的默认值保持一致（tls / 空引擎 / 倍率 1 / 启用）。 */
const defaults = () => ({
  name: '',
  protocol: 'tls',
  engine: '',
  ip_preference: '',
  probe_target_host: '',
  probe_target_port: '',
  traffic_ratio: 1,
  sort: 0,
  status: 1,
})

const form = ref(defaults())
const errors = ref({})

/** 编辑回填：后端字段 → 表单；缺字段退回默认值，不把 undefined 灌进输入框。 */
const fill = (t) => {
  const d = defaults()
  if (!t) {
    form.value = d
    return
  }
  form.value = {
    name: t.name ?? d.name,
    protocol: t.protocol || d.protocol,
    engine: t.engine || '',
    ip_preference: t.ip_preference || '',
    probe_target_host: t.probe_target_host || '',
    probe_target_port: t.probe_target_port || '',
    traffic_ratio: typeof t.traffic_ratio === 'number' ? t.traffic_ratio : d.traffic_ratio,
    sort: typeof t.sort === 'number' ? t.sort : d.sort,
    status: typeof t.status === 'number' ? t.status : d.status,
  }
}

// 每次打开都重新填一次：上一次编辑的内容不能漏进下一次新建。
watch(
  () => props.modelValue,
  (open) => {
    if (!open) return
    errors.value = {}
    fill(props.tunnel)
  },
  { immediate: true },
)

const close = () => emit('update:modelValue', false)

const submit = () => {
  const found = validateTunnelForm(form.value)
  errors.value = found
  if (Object.keys(found).length) return
  emit('submit', buildTunnelPayload(form.value))
}
</script>

<template>
  <Modal
    :model-value="modelValue"
    :title="isEdit ? '编辑线路' : '新建线路'"
    width="560px"
    @update:model-value="emit('update:modelValue', $event)"
  >
    <div class="ch-form tn-form">
      <label class="ch-field">
        <span>线路名称 <em class="tn-required">*</em></span>
        <Input
          v-model="form.name"
          placeholder="如：香港 → 东京"
          :invalid="!!errors.name"
          data-test="tunnel-name"
        />
        <span v-if="errors.name" class="tn-error">{{ errors.name }}</span>
        <span v-else class="tn-hint">同一面板内线路名称不能重复</span>
      </label>

      <!-- 协议：三选一，带一句说明（对应后端 tls / ws / mtls） -->
      <div class="ch-field">
        <span>协议</span>
        <div class="tn-protocols" role="radiogroup" aria-label="线路协议">
          <button
            v-for="p in PROTOCOL_OPTIONS"
            :key="p.value"
            type="button"
            class="tn-protocol"
            :class="{ 'is-active': form.protocol === p.value }"
            role="radio"
            :aria-checked="form.protocol === p.value"
            :data-test="`tunnel-protocol-${p.value}`"
            @click="form.protocol = p.value"
          >
            <span class="tn-protocol-name">{{ p.label }}</span>
            <span class="tn-protocol-desc">{{ p.desc }}</span>
          </button>
        </div>
      </div>

      <label class="ch-field">
        <span>转发引擎</span>
        <Select
          v-model="form.engine"
          :options="ENGINE_OPTIONS"
          placeholder="面板内置（默认）"
          data-test="tunnel-engine"
        />
        <span class="tn-hint">
          {{ form.engine === 'realm'
            ? 'realm：入口节点上由 realm 进程转发，占用低；不支持限速与连接数限制。'
            : form.engine === 'builtin'
              ? 'builtin：使用节点上预装的转发组件，配置简单。'
              : '面板内置：由节点 agent 直接转发，支持限速与连接数限制（推荐）。' }}
        </span>
      </label>

      <label class="ch-field">
        <span>IP 偏好</span>
        <Select
          v-model="form.ip_preference"
          :options="IP_PREFERENCE_OPTIONS"
          placeholder="跟随节点（不强制）"
          data-test="tunnel-ip-preference"
        />
        <span class="tn-hint">节点同时有 IPv4 / IPv6 时，线路连接使用的地址类型。</span>
      </label>

      <div class="tn-probe">
        <div class="ch-field tn-probe-host">
          <span>探测目标 Host</span>
          <Input v-model="form.probe_target_host" placeholder="留空则跟随节点默认" data-test="tunnel-probe-host" />
        </div>
        <div class="ch-field tn-probe-port">
          <span>端口</span>
          <Input
            v-model="form.probe_target_port"
            type="number"
            mono
            placeholder="443"
            :invalid="!!errors.probe_target_port"
            data-test="tunnel-probe-port"
          />
        </div>
      </div>
      <span v-if="errors.probe_target_port" class="tn-error tn-error--block">{{ errors.probe_target_port }}</span>
      <span v-else class="tn-hint tn-hint--block">用于线路质量探测（延迟），留空不影响转发。</span>

      <div class="tn-form-row">
        <label class="ch-field">
          <span>流量倍率</span>
          <Input
            v-model="form.traffic_ratio"
            type="number"
            mono
            placeholder="1"
            :invalid="!!errors.traffic_ratio"
            data-test="tunnel-ratio"
          />
          <span v-if="errors.traffic_ratio" class="tn-error">{{ errors.traffic_ratio }}</span>
          <span v-else class="tn-hint">0-1000，1 表示按实际流量计。</span>
        </label>
        <label class="ch-field">
          <span>排序值</span>
          <Input v-model="form.sort" type="number" mono placeholder="0" :invalid="!!errors.sort" data-test="tunnel-sort" />
          <span v-if="errors.sort" class="tn-error">{{ errors.sort }}</span>
          <span v-else class="tn-hint">越小越靠前。</span>
        </label>
      </div>

      <label class="ch-check-row">
        <input type="checkbox" :checked="form.status === 1" data-test="tunnel-status" @change="form.status = $event.target.checked ? 1 : 0" />
        <span>创建后立即启用（停用的线路不会下发到入口节点）</span>
      </label>
    </div>

    <template #footer>
      <Button variant="secondary" size="sm" @click="close">取消</Button>
      <Button variant="primary" size="sm" :loading="saving" data-test="tunnel-submit" @click="submit">
        {{ isEdit ? '保存' : '创建' }}
      </Button>
    </template>
  </Modal>
</template>

<style scoped src="@/assets/styles/pages/admin/Tunnel.css"></style>
