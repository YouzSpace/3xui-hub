<script setup>
/**
 * 入口端口编辑器：一行 = 一个（节点, 端口）。
 *
 * 后端 PUT 带 ports 数组 = 整体替换，所以这里编辑的是完整列表，不追踪增删差量。
 * 「选节点（多选）→ 每个节点填端口」的批量入口也在这里：选中几个节点就新增几行，
 * 每行仍可单独改端口 / 删掉。
 *
 * 校验由 forwardModel.validatePortRows 统一做（与后端同口径），这里只负责收集。
 */
import { ref, computed } from 'vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Input from '@/components/ui/Input.vue'
import Select from '@/components/ui/Select.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'

const props = defineProps({
  modelValue: { type: Array, default: () => [] },
  // 可选节点：[{ id, name }]
  nodes: { type: Array, default: () => [] },
  // 后端/前端校验给出的整体错误文案
  error: { type: String, default: '' },
})

const emit = defineEmits(['update:modelValue'])

const rows = computed(() => props.modelValue || [])
const bulkNodes = ref([])
const bulkPort = ref('')

const nodeOptions = computed(() =>
  (props.nodes || []).map((n) => ({ label: n.name || `#${n.id}`, value: Number(n.id) })),
)

const setRows = (next) => emit('update:modelValue', next)

const nodeNameOf = (nodeId) => {
  const hit = (props.nodes || []).find((n) => Number(n.id) === Number(nodeId))
  return hit ? hit.name || `#${hit.id}` : `#${nodeId}`
}

const addRow = () => {
  // 新行默认选第一个还没用过的节点，减少手工点击
  const used = new Set(rows.value.map((r) => Number(r.node_id)))
  const free = (props.nodes || []).find((n) => !used.has(Number(n.id))) || (props.nodes || [])[0]
  setRows([...rows.value, { node_id: free ? Number(free.id) : 0, port: '', in_ip: '' }])
}

const removeRow = (index) => {
  setRows(rows.value.filter((_, i) => i !== index))
}

const updateRow = (index, patch) => {
  setRows(rows.value.map((row, i) => (i === index ? { ...row, ...patch } : row)))
}

/** 批量：选中的每个节点各加一行，端口可先空着逐行填。 */
const applyBulk = () => {
  const picked = Array.isArray(bulkNodes.value) ? bulkNodes.value : []
  if (!picked.length) return
  const next = [...rows.value]
  for (const id of picked) {
    const nodeId = Number(id)
    // 同一节点同一端口才叫重复；这里只避免完全相同的行
    if (next.some((r) => Number(r.node_id) === nodeId && String(r.port) === String(bulkPort.value))) continue
    next.push({ node_id: nodeId, port: bulkPort.value === '' ? '' : String(bulkPort.value), in_ip: '' })
  }
  setRows(next)
  bulkNodes.value = []
  bulkPort.value = ''
}

const clearAll = () => setRows([])
</script>

<template>
  <div class="fw-ports">
    <div class="fw-ports-head">
      <span class="fw-ports-title">入口端口</span>
      <span class="fw-ports-hint">在哪些节点上开哪个端口；提交时整体替换</span>
    </div>

    <div v-if="rows.length" class="fw-port-rows">
      <div v-for="(row, i) in rows" :key="i" class="fw-port-row">
        <Select
          :model-value="row.node_id || null"
          :options="nodeOptions"
          placeholder="选择节点"
          size="sm"
          wrapper-class="fw-port-node"
          @update:model-value="(v) => updateRow(i, { node_id: v })"
        />
        <Input
          :model-value="row.port"
          type="number"
          placeholder="端口"
          size="sm"
          @update:model-value="(v) => updateRow(i, { port: v })"
        />
        <Input
          :model-value="row.in_ip"
          placeholder="监听 IP（留空=0.0.0.0）"
          size="sm"
          @update:model-value="(v) => updateRow(i, { in_ip: v })"
        />
        <button class="fw-icon-btn fw-icon-btn--danger" type="button" title="删除这行" @click="removeRow(i)">
          <Icon name="trash" :size="16" />
        </button>
        <span class="fw-port-node-hint">{{ nodeNameOf(row.node_id) }}</span>
      </div>
    </div>
    <p v-else class="fw-ports-empty">还没有入口端口 —— 添加一行，或在下面批量添加</p>

    <p v-if="error" class="fw-field-error">{{ error }}</p>

    <div class="fw-ports-actions">
      <Button variant="secondary" size="sm" :disabled="!nodes.length" @click="addRow">
        <Icon name="plus" :size="14" /> 加一行
      </Button>
      <Button v-if="rows.length" variant="ghost" size="sm" @click="clearAll">清空</Button>
    </div>

    <div class="fw-port-bulk">
      <MultiSelect
        v-model="bulkNodes"
        :options="nodeOptions"
        placeholder="批量选节点（可多选）"
        size="sm"
        wrapper-class="fw-port-bulk-nodes"
      />
      <div class="fw-port-bulk-port">
        <Input
          v-model="bulkPort"
          type="number"
          placeholder="统一端口（可留空逐行填）"
          size="sm"
        />
      </div>
      <Button variant="secondary" size="sm" :disabled="!bulkNodes.length" @click="applyBulk">
        添加所选节点
      </Button>
    </div>
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/forward.css"></style>
