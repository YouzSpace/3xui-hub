<script setup>
/**
 * 订阅模板编辑器（Clash YAML / sing-box JSON 共用）。
 *
 * 只负责「编辑 + 状态展示」：模板内容由父组件持有（v-model），校验结果、默认模板、
 * 额外快捷按钮都从父组件传入 —— 这样保存时的拦截与编辑器里的红字永远是同一份结果。
 *
 * 空值语义在组件外面定死了，这里只把它写明白：留空 = 使用内置默认模板。
 */
import { nextTick, ref } from 'vue'
import Button from '@/components/ui/Button.vue'
import Icon from '@/components/ui/Icon.vue'
import { insertAtCursor } from '@/composables/subscriptionTemplates'

const props = defineProps({
  modelValue: { type: String, default: '' },
  title: { type: String, required: true },
  language: { type: String, default: 'clash', validator: (v) => ['clash', 'singbox'].includes(v) },
  rows: { type: Number, default: 16 },
  placeholder: { type: String, default: '' },
  /** 父组件正在拉「内置默认模板」（按钮转圈用）。 */
  loadingDefault: { type: Boolean, default: false },
  /** 父组件算好的校验结果 { ok, message, line, lineText }。 */
  validation: { type: Object, default: () => ({ ok: true, message: '', line: null, lineText: '' }) },
})

const emit = defineEmits(['update:modelValue', 'load-default', 'insert'])

const textareaRef = ref(null)

// 当前模板来自哪里：留空 = 内置默认，否则 = 自定义。文案必须和空值语义一致。
const usingDefault = () => String(props.modelValue || '').trim() === ''

const onInput = (e) => emit('update:modelValue', e.target.value)

/**
 * 在光标处插入占位符（sing-box 的 __ALL__ / __TAGS__）。
 *
 * 插入后把光标挪到片段末尾并聚焦，管理员能接着往下写；同时把最终文本 emit 给
 * 父组件（父组件负责占位符高亮等编辑器状态）。
 */
async function insertSnippet(snippet) {
  const el = textareaRef.value
  const start = el ? el.selectionStart : String(props.modelValue || '').length
  const end = el ? el.selectionEnd : start
  const { text, cursor } = insertAtCursor(props.modelValue, start, end, snippet)
  emit('update:modelValue', text)
  emit('insert', snippet)
  await nextTick()
  if (el) {
    el.focus()
    el.setSelectionRange(cursor, cursor)
  }
}

// 供父组件通过 ref 调（sing-box 的快捷按钮在页面上、编辑器在组件里）。
defineExpose({ insertSnippet })

</script>

<template>
  <div class="tpl-editor">
    <div class="tpl-editor-head">
      <h4 class="tpl-editor-title">{{ title }}</h4>
      <span class="tpl-editor-state" :class="{ 'tpl-editor-state--custom': !usingDefault() }">
        {{ usingDefault() ? '当前：内置默认模板' : '当前：自定义模板' }}
      </span>
    </div>

    <slot name="description" />

    <textarea
      ref="textareaRef"
      class="tpl-editor-textarea"
      :class="{ 'tpl-editor-textarea--invalid': !validation.ok }"
      :rows="rows"
      spellcheck="false"
      autocomplete="off"
      :placeholder="placeholder || '留空使用内置默认模板'"
      :value="modelValue"
      @input="onInput"
    ></textarea>

    <!-- 校验结果：错误带行号与原行文本，比只给一句英文报错好定位 -->
    <div v-if="!validation.ok" class="tpl-editor-status tpl-editor-status--error" role="alert">
      <Icon name="warning" :size="16" />
      <div class="tpl-editor-status-body">
        <span>
          <template v-if="validation.line">第 {{ validation.line }} 行：</template>
          {{ validation.message }}
        </span>
        <code v-if="validation.lineText" class="tpl-editor-status-line">{{ validation.lineText }}</code>
      </div>
    </div>
    <div v-else-if="!usingDefault()" class="tpl-editor-status tpl-editor-status--ok">
      <Icon name="check" :size="16" />
      <span>{{ language === 'singbox' ? 'JSON 结构正常' : '结构检查通过' }}</span>
      <span v-if="$slots.status" class="tpl-editor-status-extra"><slot name="status" /></span>
    </div>

    <div class="tpl-editor-actions">
      <slot name="actions" />
      <Button variant="secondary" size="sm" :disabled="loadingDefault" @click="emit('load-default')">
        <Icon name="refresh" :size="16" /> {{ loadingDefault ? '读取中...' : '载入默认' }}
      </Button>
      <Button variant="ghost" size="sm" :disabled="usingDefault()" @click="emit('update:modelValue', '')">
        清空（用默认）
      </Button>
    </div>

    <slot name="footer" />
  </div>
</template>

<style scoped src="@/assets/styles/components/admin/TemplateEditor.css"></style>
