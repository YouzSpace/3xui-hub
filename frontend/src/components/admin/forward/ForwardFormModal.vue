<script setup>
/**
 * 新建 / 编辑转发规则弹窗（FLYX forward-form-modal 的 Vue 版）。
 *
 * 字段对齐后端 RelayForwardInput：
 *   name / tunnel_id / remote_addr / strategy / max_conn / ip_max_conn /
 *   proxy_protocol{,_receive,_send} / status / ports[]
 *
 * 页面容器持有表单状态与提交逻辑（Forward.vue），这里只负责渲染 + 把改动 emit 回去，
 * 这样单测可以直接对页面组件做断言，不用再去翻弹窗内部状态。
 */
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import ForwardPortEditor from './ForwardPortEditor.vue'
import { STRATEGY_OPTIONS } from './forwardModel'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  editing: { type: Boolean, default: false },
  form: { type: Object, required: true },
  errors: { type: Object, default: () => ({}) },
  saving: { type: Boolean, default: false },
  tunnels: { type: Array, default: () => [] },
  nodes: { type: Array, default: () => [] },
})

const emit = defineEmits(['update:modelValue', 'update:form', 'submit'])

const patch = (key, value) => emit('update:form', { ...props.form, [key]: value })

const tunnelOptions = () => props.tunnels.map((t) => ({ label: t.name, value: Number(t.id) }))

const toggle = (key) => patch(key, Number(props.form[key]) === 1 ? 0 : 1)

const submit = () => emit('submit')
</script>

<template>
  <Modal
    :model-value="modelValue"
    :title="editing ? '编辑转发规则' : '新建转发规则'"
    width="640px"
    @update:model-value="(v) => emit('update:modelValue', v)"
  >
    <div class="fw-form">
      <label class="ch-field-6">
        <span class="fw-label">规则名称</span>
        <Input
          :model-value="form.name"
          placeholder="例如 港一 → 日本落地"
          :invalid="!!errors.name"
          @update:model-value="(v) => patch('name', v)"
        />
        <span v-if="errors.name" class="fw-field-error">{{ errors.name }}</span>
      </label>

      <label class="ch-field-6">
        <span class="fw-label">所属线路</span>
        <Select
          :model-value="form.tunnel_id || null"
          :options="tunnelOptions()"
          placeholder="请选择线路"
          :disabled="!tunnels.length"
          @update:model-value="(v) => patch('tunnel_id', v)"
        />
        <span v-if="!tunnels.length" class="fw-field-hint">还没有线路 —— 请先到「隧道」页新建</span>
        <span v-if="errors.tunnel_id" class="fw-field-error">{{ errors.tunnel_id }}</span>
      </label>

      <label class="ch-field-6">
        <span class="fw-label">落地地址（host:port）</span>
        <Input
          :model-value="form.remote_addr"
          placeholder="例如 203.0.113.10:443 或 example.com:8443"
          mono
          :invalid="!!errors.remote_addr"
          @update:model-value="(v) => patch('remote_addr', v)"
        />
        <span class="fw-field-hint">单个地址；IPv6 写成 [2001:db8::1]:443</span>
        <span v-if="errors.remote_addr" class="fw-field-error">{{ errors.remote_addr }}</span>
      </label>

      <div class="fw-grid-2">
        <label class="ch-field-6">
          <span class="fw-label">策略</span>
          <Select
            :model-value="form.strategy"
            :options="STRATEGY_OPTIONS"
            @update:model-value="(v) => patch('strategy', v)"
          />
        </label>
        <label class="ch-field-6">
          <span class="fw-label">状态</span>
          <Select
            :model-value="form.status"
            :options="[{ label: '启用', value: 1 }, { label: '停用', value: 0 }]"
            @update:model-value="(v) => patch('status', v)"
          />
        </label>
      </div>

      <div class="fw-grid-2">
        <label class="ch-field-6">
          <span class="fw-label">总连接数上限</span>
          <Input
            :model-value="form.max_conn"
            type="number"
            placeholder="0 = 不限"
            :invalid="!!errors.max_conn"
            @update:model-value="(v) => patch('max_conn', v)"
          />
          <span v-if="errors.max_conn" class="fw-field-error">{{ errors.max_conn }}</span>
        </label>
        <label class="ch-field-6">
          <span class="fw-label">单 IP 连接数上限</span>
          <Input
            :model-value="form.ip_max_conn"
            type="number"
            placeholder="0 = 不限"
            :invalid="!!errors.ip_max_conn"
            @update:model-value="(v) => patch('ip_max_conn', v)"
          />
          <span v-if="errors.ip_max_conn" class="fw-field-error">{{ errors.ip_max_conn }}</span>
        </label>
      </div>
      <p class="fw-field-hint">
        限速档位（总 / 单 IP）由后端的限速表提供，当前接口还没有查询入口，暂未开放设置。
      </p>

      <div class="fw-switches">
        <span class="fw-label">PROXY protocol</span>
        <label class="ch-check-row">
          <input type="checkbox" :checked="Number(form.proxy_protocol) === 1" @change="toggle('proxy_protocol')" />
          <span>总开关</span>
        </label>
        <label class="ch-check-row">
          <input type="checkbox" :checked="Number(form.proxy_protocol_receive) === 1" @change="toggle('proxy_protocol_receive')" />
          <span>接收（入口读取上游真实 IP）</span>
        </label>
        <label class="ch-check-row">
          <input type="checkbox" :checked="Number(form.proxy_protocol_send) === 1" @change="toggle('proxy_protocol_send')" />
          <span>发送（向落地透传客户端真实 IP）</span>
        </label>
      </div>

      <ForwardPortEditor
        :model-value="form.ports"
        :nodes="nodes"
        :error="errors.ports"
        @update:model-value="(v) => patch('ports', v)"
      />
    </div>

    <template #footer>
      <Button variant="secondary" size="sm" @click="emit('update:modelValue', false)">取消</Button>
      <Button variant="primary" size="sm" :loading="saving" @click="submit">
        {{ editing ? '保存修改' : '创建规则' }}
      </Button>
    </template>
  </Modal>
</template>

<style scoped src="@/assets/styles/components/admin/forward.css"></style>
