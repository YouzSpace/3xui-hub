<script setup>
/**
 * 导入 / 导出弹窗。
 *
 * 导出：把当前（筛选后的）规则列表导成 JSON 数组，格式与导入解析器同构，
 *       导出的文件可以原样导回（含入口端口，能还原到原节点）。
 * 导入：对齐 FLYX 的 import-format（dest / listen_port / name，兼容常见别名），
 *       也接受导出得到的数组；每条独立成败，失败原因逐条列出。
 *
 * 真正的创建请求由页面（Forward.vue）串行执行 —— 这里只收文本和选项、显示结果。
 */
import { ref, computed } from 'vue'
import Modal from '@/components/ui/Modal.vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import Select from '@/components/ui/Select.vue'
import MultiSelect from '@/components/ui/MultiSelect.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import { buildExportItems } from './forwardModel'

const props = defineProps({
  modelValue: { type: Boolean, default: false },
  rows: { type: Array, default: () => [] },
  tunnels: { type: Array, default: () => [] },
  nodes: { type: Array, default: () => [] },
  importing: { type: Boolean, default: false },
  importResults: { type: Array, default: () => [] },
})

const emit = defineEmits(['update:modelValue', 'import'])

const tab = ref('export')
const importText = ref('')
const importTunnelId = ref(null)
const importNodeIds = ref([])

const tunnelOptions = computed(() =>
  props.tunnels.map((t) => ({ label: t.name, value: Number(t.id) })),
)
const nodeOptions = computed(() =>
  props.nodes.map((n) => ({ label: n.name || `#${n.id}`, value: Number(n.id) })),
)

const tunnelNameOf = (id) => props.tunnels.find((t) => Number(t.id) === Number(id))?.name || ''
const nodeNameOf = (id) => props.nodes.find((n) => Number(n.id) === Number(id))?.name || ''

const exportText = computed(() => {
  const items = buildExportItems(props.rows, { tunnelNameOf, nodeNameOf })
  return items.length ? JSON.stringify(items, null, 2) : ''
})

const open = (v) => emit('update:modelValue', v)

const doImport = () => {
  emit('import', {
    text: importText.value,
    tunnelId: importTunnelId.value,
    nodeIds: importNodeIds.value,
  })
}

const resetImport = () => {
  importText.value = ''
  importTunnelId.value = null
  importNodeIds.value = []
}

/** 下载：只在用户点按钮时触发一次 Blob 下载（不常驻内存）。 */
const download = () => {
  if (!exportText.value) return
  const blob = new Blob([exportText.value], { type: 'application/json' })
  const url = URL.createObjectURL(blob)
  const a = document.createElement('a')
  a.href = url
  a.download = `forwards-${new Date().toISOString().slice(0, 10)}.json`
  a.click()
  URL.revokeObjectURL(url)
}

const okCount = computed(() => props.importResults.filter((r) => r.success).length)
</script>

<template>
  <Modal
    :model-value="modelValue"
    title="导入 / 导出规则"
    width="720px"
    @update:model-value="open"
  >
    <div class="fw-ie">
      <div class="fw-ie-tabs" role="tablist">
        <button
          type="button"
          class="fw-ie-tab"
          :class="{ active: tab === 'export' }"
          role="tab"
          :aria-selected="tab === 'export'"
          @click="tab = 'export'"
        >导出</button>
        <button
          type="button"
          class="fw-ie-tab"
          :class="{ active: tab === 'import' }"
          role="tab"
          :aria-selected="tab === 'import'"
          @click="tab = 'import'"
        >导入</button>
      </div>

      <template v-if="tab === 'export'">
        <p class="fw-field-hint">
          导出当前 {{ rows.length }} 条规则为 JSON（包含落地地址与入口端口，可直接再导入）。
        </p>
        <textarea
          v-if="exportText"
          class="fw-ie-text fw-ie-text--out"
          readonly
          :value="exportText"
          rows="12"
        ></textarea>
        <p v-else class="ch-empty-sm">没有可导出的规则</p>
        <div v-if="exportText" class="fw-ie-actions">
          <CopyButton :text="exportText" label="复制" />
          <Button variant="secondary" size="sm" @click="download">
            <Icon name="package" :size="14" /> 下载 JSON
          </Button>
        </div>
      </template>

      <template v-else>
        <p class="fw-field-hint">
          每行一个 JSON 对象，或整段 JSON 数组。字段：dest（落地地址，字符串数组）、
          name（规则名）、listen_port（入口端口，可省略）、可选 tunnel_id / ports / strategy。
        </p>
        <p class="fw-field-hint">
          没带 ports 时，用下面选的节点 + listen_port 生成入口；没选节点则只建规则、不开入口。
        </p>

        <div class="fw-grid-2">
          <label class="ch-field-6">
            <span class="fw-label">导入到线路（可选，覆盖条目里的 tunnel_id）</span>
            <Select
              v-model="importTunnelId"
              :options="tunnelOptions"
              placeholder="不指定则用条目里的 tunnel_id"
            />
          </label>
          <label class="ch-field-6">
            <span class="fw-label">默认入口节点（可选，多选）</span>
            <MultiSelect v-model="importNodeIds" :options="nodeOptions" placeholder="不指定则不开入口" />
          </label>
        </div>

        <textarea
          v-model="importText"
          class="fw-ie-text"
          rows="10"
          placeholder='例如：{"dest":["203.0.113.10:443"],"listen_port":20001,"name":"港一 → 日本"}'
        ></textarea>

        <div v-if="importResults.length" class="fw-ie-result">
          <div class="fw-ie-result-head">
            成功 {{ okCount }} / 共 {{ importResults.length }}
          </div>
          <ul class="fw-ie-result-list">
            <li v-for="(r, i) in importResults" :key="i" :class="r.success ? 'is-ok' : 'is-bad'">
              <Icon :name="r.success ? 'check' : 'x'" :size="14" />
              <span class="fw-ie-result-name">{{ r.name || r.line }}</span>
              <span class="fw-ie-result-msg">{{ r.message }}</span>
            </li>
          </ul>
        </div>

        <div class="fw-ie-actions">
          <Button variant="ghost" size="sm" :disabled="importing" @click="resetImport">清空</Button>
          <Button variant="primary" size="sm" :loading="importing" :disabled="!importText.trim()" @click="doImport">
            开始导入
          </Button>
        </div>
      </template>
    </div>
  </Modal>
</template>

<style scoped src="@/assets/styles/components/admin/forward.css"></style>
