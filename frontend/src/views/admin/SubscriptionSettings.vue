<script setup>
/**
 * 订阅格式配置：管理订阅链接支持的格式（Clash、Sing-box 等）+ 两种模板。
 *
 * 模板能力只有两套（后端口径见 server/internal/subscription）：
 *   - Clash：整段 YAML，服务端渲染时替换 {{proxies}} / {{app_name}}；
 *   - sing-box：整段 JSON，服务端替换 "__ALL__" / "__TAGS__"。
 * Xray（base64）是纯链接列表，没有模板概念，所以只给说明不给输入框。
 *
 * 空值语义：两个模板留空 = 服务端使用内置默认模板。编辑器里的「当前：内置默认」
 * 与保存按钮旁的提示说的是同一件事。
 */
import { ref, computed, onMounted } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Icon from '@/components/ui/Icon.vue'
import Modal from '@/components/ui/Modal.vue'
import CopyButton from '@/components/ui/CopyButton.vue'
import TemplateEditor from '@/components/admin/subscription/TemplateEditor.vue'
import ClientCompatMatrix from '@/components/admin/subscription/ClientCompatMatrix.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'
import {
  SINGBOX_ALL_SLOT,
  SINGBOX_TAGS_SLOT,
  renderClashPreview,
  singboxSlotsIn,
  validateClashTemplate,
  validateSingboxTemplate,
} from '@/composables/subscriptionTemplates'

const toast = useToast()
const loading = ref(false)
const saving = ref(false)

const form = ref({
  sub_clash_enabled: '0',
  sub_singbox_enabled: '0',
  sub_surge_enabled: '0',
  sub_show_traffic: '0',
  sub_show_expire: '0',
  sub_show_flag: '0',
  sub_show_userid: '0',
  sub_rename_enabled: '0',
  sub_rename_regex: '',
  sub_rename_replacement: '',
  sub_custom_info_enabled: '0',
  sub_custom_info_text: '',
  sub_title: '',
  sub_clash_template: '',
  sub_singbox_template: '',
})

const load = async () => {
  loading.value = true
  try {
    const data = await adminApi.getSubscriptionSettings()
    form.value = { ...form.value, ...data }
  } catch (e) {
    toast.error('加载失败')
  } finally {
    loading.value = false
  }
}

// 编辑期校验（与后端同一套口径，见 composables/subscriptionTemplates.js）。
// 模板留空合法（= 用内置默认），所以校验通过不代表「模板已经写了」。
const clashValidation = computed(() => validateClashTemplate(form.value.sub_clash_template))
const singboxValidation = computed(() => validateSingboxTemplate(form.value.sub_singbox_template))
const hasTemplateError = computed(() => !clashValidation.value.ok || !singboxValidation.value.ok)

// 保存前本地先拦一次（按钮已禁用，这里是最后一道保险）。
const save = async () => {
  if (hasTemplateError.value) {
    const which = clashValidation.value.ok ? 'sing-box 模板' : 'Clash 模板'
    toast.error(`${which}还有错误，按编辑器里的提示修正后再保存`)
    return
  }
  saving.value = true
  try {
    await adminApi.updateSubscriptionSettings(form.value)
    toast.success('保存成功')
  } catch (e) {
    // 后端 400 的 msg 带具体错误（含 YAML 语法行号），原样展示
    toast.error(e.message || '保存失败')
  } finally {
    saving.value = false
  }
}

const toggleFormat = (key) => {
  form.value[key] = form.value[key] === '1' ? '0' : '1'
}

// ── Clash 模板：载入默认 / 预览 ──
const loadingClashDefault = ref(false)
const loadClashDefault = async () => {
  loadingClashDefault.value = true
  try {
    const tmpl = await adminApi.getDefaultClashTemplate()
    form.value.sub_clash_template = typeof tmpl === 'string' ? tmpl : ''
  } catch (e) {
    toast.error('读取默认模板失败')
  } finally {
    loadingClashDefault.value = false
  }
}

const clashPreviewOpen = ref(false)
const clashPreviewText = computed(() => renderClashPreview(form.value.sub_clash_template, form.value.sub_title))
const openClashPreview = () => {
  clashPreviewOpen.value = true
}

// ── sing-box 模板：载入默认 / 占位符快捷插入 ──
const loadingSingboxDefault = ref(false)
const loadSingboxDefault = async () => {
  loadingSingboxDefault.value = true
  try {
    const tmpl = await adminApi.getDefaultSingboxTemplate()
    form.value.sub_singbox_template = typeof tmpl === 'string' ? tmpl : ''
  } catch (e) {
    toast.error('读取默认模板失败')
  } finally {
    loadingSingboxDefault.value = false
  }
}

const singboxEditorRef = ref(null)
const singboxSlots = computed(() => singboxSlotsIn(form.value.sub_singbox_template))
const insertSingboxSlot = (slot) => singboxEditorRef.value?.insertSnippet(slot)

onMounted(load)
</script>

<template>
  <div class="sub-settings">
    <h1 class="sub-settings-title">订阅配置</h1>

    <Card>
      <div class="sub-settings-form">
        <!-- 订阅格式开关 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">订阅格式</h3>
          <p class="sub-settings-section-desc">开启后用户的订阅链接将支持对应的格式</p>

          <div class="sub-settings-formats">
            <div
              class="sub-settings-format-card"
              :class="{ 'sub-settings-format-card--active': form.sub_clash_enabled === '1' }"
              @click="toggleFormat('sub_clash_enabled')"
            >
              <div class="sub-settings-format-icon">
                <img src="/images/clash.png" alt="Clash" class="sub-settings-format-img" />
              </div>
              <div class="sub-settings-format-info">
                <span class="sub-settings-format-name">Clash / FlClash</span>
                <span class="sub-settings-format-desc">Clash YAML 格式</span>
              </div>
              <div class="sub-settings-format-toggle">
                <div class="sub-settings-toggle" :class="{ 'sub-settings-toggle--on': form.sub_clash_enabled === '1' }">
                  <div class="sub-settings-toggle-knob"></div>
                </div>
              </div>
            </div>

            <div
              class="sub-settings-format-card"
              :class="{ 'sub-settings-format-card--active': form.sub_singbox_enabled === '1' }"
              @click="toggleFormat('sub_singbox_enabled')"
            >
              <div class="sub-settings-format-icon">
                <img src="/images/singbox.svg" alt="Sing-box" class="sub-settings-format-img" />
              </div>
              <div class="sub-settings-format-info">
                <span class="sub-settings-format-name">Sing-box / NekoBox</span>
                <span class="sub-settings-format-desc">Sing-box JSON 格式</span>
              </div>
              <div class="sub-settings-format-toggle">
                <div class="sub-settings-toggle" :class="{ 'sub-settings-toggle--on': form.sub_singbox_enabled === '1' }">
                  <div class="sub-settings-toggle-knob"></div>
                </div>
              </div>
            </div>

            <div
              class="sub-settings-format-card"
              :class="{ 'sub-settings-format-card--active': form.sub_surge_enabled === '1' }"
              data-test="format-surge"
              @click="toggleFormat('sub_surge_enabled')"
            >
              <div class="sub-settings-format-icon">
                <Icon name="settings" class="sub-settings-format-img" />
              </div>
              <div class="sub-settings-format-info">
                <span class="sub-settings-format-name">Surge</span>
                <span class="sub-settings-format-desc">Surge INI 配置</span>
              </div>
              <div class="sub-settings-format-toggle">
                <div class="sub-settings-toggle" :class="{ 'sub-settings-toggle--on': form.sub_surge_enabled === '1' }">
                  <div class="sub-settings-toggle-knob"></div>
                </div>
              </div>
            </div>
          </div>
        </div>

        <ClientCompatMatrix />

        <!-- 订阅标题 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">订阅标题</h3>
          <p class="sub-settings-section-desc">客户端导入订阅后显示的名称（全站统一）</p>

          <div class="sub-settings-field">
            <Input
              v-model="form.sub_title"
              placeholder="留空则显示地址自带名称"
            />
            <p class="sub-settings-field-hint">留空则客户端显示订阅地址自带名称（即现在的一串数字）</p>
          </div>
        </div>

        <!-- 订阅内容控制 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">订阅内容</h3>
          <p class="sub-settings-section-desc">控制订阅链接中包含的信息</p>

          <div class="sub-settings-options">
            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_show_traffic === '1'"
                @change="form.sub_show_traffic = form.sub_show_traffic === '1' ? '0' : '1'"
              />
              <span>包含流量信息</span>
            </label>

            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_show_expire === '1'"
                @change="form.sub_show_expire = form.sub_show_expire === '1' ? '0' : '1'"
              />
              <span>包含到期时间</span>
            </label>
          </div>
        </div>

        <!-- 节点名称格式 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">节点名称</h3>
          <p class="sub-settings-section-desc">控制节点名称的显示方式</p>

          <div class="sub-settings-options">
            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_show_flag === '1'"
                @change="form.sub_show_flag = form.sub_show_flag === '1' ? '0' : '1'"
              />
              <span>显示旗帜（如：🇭🇰 HK01）</span>
            </label>

            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_show_userid === '1'"
                @change="form.sub_show_userid = form.sub_show_userid === '1' ? '0' : '1'"
              />
              <span>显示用户 ID</span>
            </label>
          </div>
        </div>

        <!-- 正则重命名 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">正则重命名</h3>
          <p class="sub-settings-section-desc">使用正则表达式修改节点名称（高级功能）</p>

          <div class="sub-settings-options">
            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_rename_enabled === '1'"
                @change="form.sub_rename_enabled = form.sub_rename_enabled === '1' ? '0' : '1'"
              />
              <span>启用正则重命名</span>
            </label>
          </div>

          <div v-if="form.sub_rename_enabled === '1'" class="sub-settings-rename">
            <div class="sub-settings-field">
              <label class="sub-settings-field-label">正则表达式</label>
              <Input
                v-model="form.sub_rename_regex"
                placeholder="/HK-Mobile-(.*)/"
              />
              <p class="sub-settings-field-hint">匹配节点名称的正则表达式，如 /HK-(.*)/ 匹配 HK 开头的名称</p>
            </div>

            <div class="sub-settings-field">
              <label class="sub-settings-field-label">替换为</label>
              <Input
                v-model="form.sub_rename_replacement"
                placeholder="🇭🇰 $1"
              />
              <p class="sub-settings-field-hint">替换后的内容，$1 代表第一个捕获组，$2 代表第二个，以此类推</p>
            </div>
          </div>
        </div>

        <!-- 自定义显示 -->
        <div class="sub-settings-section">
          <h3 class="sub-settings-section-title">自定义显示</h3>
          <p class="sub-settings-section-desc">随订阅下发的信息条目（公告/联系方式/使用说明），每行一条</p>

          <div class="sub-settings-options">
            <label class="sub-settings-option">
              <input
                type="checkbox"
                :checked="form.sub_custom_info_enabled === '1'"
                @change="form.sub_custom_info_enabled = form.sub_custom_info_enabled === '1' ? '0' : '1'"
              />
              <span>启用自定义显示</span>
            </label>
          </div>

          <div v-if="form.sub_custom_info_enabled === '1'" class="sub-settings-rename">
            <div class="sub-settings-field">
              <label class="sub-settings-field-label">信息内容</label>
              <textarea
                v-model="form.sub_custom_info_text"
                class="sub-settings-textarea"
                rows="5"
                placeholder="每行一条信息，空行忽略"
              ></textarea>
              <p class="sub-settings-field-hint">每行生成一个信息条目，排在真实节点之前，空行忽略</p>
            </div>
          </div>
        </div>

        <!-- 订阅模板：Clash / sing-box 可编辑，Xray 只读说明 -->
        <div class="sub-settings-section" data-test="sub-templates">
          <h3 class="sub-settings-section-title">订阅模板</h3>
          <p class="sub-settings-section-desc">
            决定订阅里除了节点之外的结构（DNS、代理组、分流规则等）。
            <strong>模板留空 = 使用内置默认模板</strong>，不会影响用户能不能导入。
          </p>

          <div class="sub-templates">
            <!-- Clash：整段 YAML -->
            <div class="sub-template-card" data-test="tpl-clash">
              <TemplateEditor
                v-model="form.sub_clash_template"
                title="Clash / mihomo（YAML）"
                language="clash"
                :rows="16"
                :loading-default="loadingClashDefault"
                :validation="clashValidation"
                placeholder="留空使用内置默认模板；点「载入默认」拿到默认内容再改"
                @load-default="loadClashDefault"
              >
                <template #description>
                  <p class="sub-settings-field-hint">
                    占位符：<code v-pre>{{proxies}}</code> 节点列表（<strong>必须保留</strong>）、
                    <code v-pre>{{app_name}}</code> 站点标题（可选）。代理组里写
                    <code v-pre>- "regex:香港|HK"</code> 会自动展开成匹配的节点名。
                  </p>
                </template>
                <template #actions>
                  <Button variant="ghost" size="sm" data-test="clash-preview-btn" @click="openClashPreview">
                    <Icon name="layers" :size="16" /> 预览
                  </Button>
                </template>
              </TemplateEditor>
              <p class="sub-settings-field-hint">
                保存时服务端会按真实订阅再校验一次 YAML 语法；写坏了会拦下并告诉你错在哪。
              </p>
            </div>

            <!-- sing-box：整段 JSON，带占位符快捷插入 -->
            <div class="sub-template-card" data-test="tpl-singbox">
              <TemplateEditor
                ref="singboxEditorRef"
                v-model="form.sub_singbox_template"
                title="sing-box / NekoBox（JSON）"
                language="singbox"
                :rows="16"
                :loading-default="loadingSingboxDefault"
                :validation="singboxValidation"
                placeholder="留空使用内置默认模板；点「载入默认」拿到默认内容再改"
                @load-default="loadSingboxDefault"
              >
                <template #description>
                  <p class="sub-settings-field-hint">
                    节点会替换到占位符位置：<code>"__ALL__"</code> 展开为节点出站对象、
                    <code>"__TAGS__"</code> 展开为节点 tag（给 selector 用）。
                    <strong>两个占位符都要带引号</strong>，且至少保留一个；写好后下方会实时检查 JSON。
                  </p>
                </template>
                <template #status>
                  占位符：__ALL__ {{ singboxSlots.all ? '✓' : '缺失' }} · __TAGS__ {{ singboxSlots.tags ? '✓' : '缺失' }}
                </template>
                <template #actions>
                  <Button variant="ghost" size="sm" data-test="insert-all" @click="insertSingboxSlot(SINGBOX_ALL_SLOT)">
                    <Icon name="plus" :size="16" /> 插入 __ALL__
                  </Button>
                  <Button variant="ghost" size="sm" data-test="insert-tags" @click="insertSingboxSlot(SINGBOX_TAGS_SLOT)">
                    <Icon name="plus" :size="16" /> 插入 __TAGS__
                  </Button>
                </template>
              </TemplateEditor>
            </div>

            <!-- Xray：纯链接列表，没有模板概念 -->
            <div class="sub-template-card sub-template-card--readonly" data-test="tpl-xray">
              <div class="sub-template-head">
                <h4 class="sub-template-title">Xray（Base64）</h4>
                <span class="sub-template-badge">只读</span>
              </div>
              <p class="sub-settings-field-hint">
                这个格式是纯链接列表（每行一条节点链接，整体 Base64 编码），
                <strong>没有模板概念</strong>，节点之外没有可自定义的结构，所以这里不需要、也不提供编辑框。
              </p>
            </div>
          </div>
        </div>

        <div class="sub-settings-actions">
          <p v-if="hasTemplateError" class="sub-settings-save-hint sub-settings-save-hint--error">
            <Icon name="warning" :size="16" /> 模板还没改好，先按上面的提示修正再保存。
          </p>
          <Button variant="primary" size="sm" :disabled="saving || hasTemplateError" @click="save">
            <Icon name="check" :size="16" /> {{ saving ? '保存中...' : '保存' }}
          </Button>
        </div>
      </div>
    </Card>

    <!-- Clash 预览：模板 + 示例节点，看节点会落在哪一段 -->
    <Modal v-model="clashPreviewOpen" title="Clash 模板预览" width="760px">
      <p class="sub-settings-field-hint">
        下面是用当前模板渲染出的效果：<code v-pre>{{proxies}}</code> 换成了两条示例节点，
        <code v-pre>{{app_name}}</code> 换成了「{{ form.sub_title || 'ControlHub' }}」。
        真实订阅里是用户的节点；代理组里的 <code>regex:</code> 行这里不展开（要真实节点名）。
      </p>
      <pre v-if="form.sub_clash_template.trim()" class="sub-template-preview">{{ clashPreviewText }}</pre>
      <p v-else class="sub-settings-field-hint">
        当前没有自定义 Clash 模板 —— 保存后会用内置默认模板渲染（点上面的「载入默认」可以把默认内容拉下来再改）。
      </p>
      <template #footer>
        <CopyButton :text="clashPreviewText" label="复制" />
        <Button variant="secondary" size="sm" @click="clashPreviewOpen = false">关闭</Button>
      </template>
    </Modal>
  </div>
</template>

<style scoped src="@/assets/styles/pages/admin/SubscriptionSettings.css"></style>
