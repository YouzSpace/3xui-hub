<script setup>
/**
 * 安全 · 管理员路径（只做壳，API 由后端任务 C 提供）。
 *
 * 把默认的 /admin 换成一段自定义前缀（字母数字连字符，2-32 位），
 * 改完旧地址立即 404，当前会话会被整体跳到新地址重新登录。
 * 后端未合入时 GET/PUT 会 404 —— 这里按「读不到就用默认值、保存时报错」降级，页面照常能编译能打开。
 */
import { onMounted, ref } from 'vue'
import Card from '@/components/ui/Card.vue'
import Button from '@/components/ui/Button.vue'
import Input from '@/components/ui/Input.vue'
import Badge from '@/components/ui/Badge.vue'
import Icon from '@/components/ui/Icon.vue'
import { adminApi } from '@/api/admin'
import { useToast } from '@/components/ui/Toast.vue'

const toast = useToast()

// 保留字（后端同口径）：这些会被站点其它路由占用，不能拿来当后台前缀。
// 注意：admin 不在里面 —— 它是出厂默认值，必须允许「改回 admin 恢复原状」。
const RESERVED = new Set([
  'api', 'login', 'register', 'dashboard', 'forgot-password',
  'node-api', 'ws', 'assets', 'vendor', 'images', 'tutorials', 'static', 'admin-api',
])
// 与后端 ValidateAdminPath 的 adminPathPattern 一致：小写字母/数字开头，只含小写字母数字连字符
const PATH_RE = /^[a-z0-9][a-z0-9-]{1,31}$/

const path = ref('admin')
const loading = ref(false)
const saving = ref(false)

const load = async () => {
  loading.value = true
  try {
    const data = await adminApi.getAdminPath()
    // 接口形状 {path}；兼容后端直接回字符串
    const p = typeof data === 'string' ? data : data?.path
    if (p) path.value = String(p)
  } catch (e) {
    // 后端未合入（404）→ 保持默认 admin，不打扰
    if (e?.code !== 404) toast.error(e?.message || '读取管理员路径失败')
  } finally {
    loading.value = false
  }
}

const validate = (v) => {
  if (!PATH_RE.test(v)) return '路径只能用字母、数字、连字符，长度 2-32'
  if (RESERVED.has(v.toLowerCase())) return `「${v}」是保留字，不能使用`
  return null
}

const save = async () => {
  const next = String(path.value || '').trim()
  const err = validate(next)
  if (err) {
    toast.error(err)
    return
  }
  saving.value = true
  try {
    const data = await adminApi.saveAdminPath(next)
    const saved = (typeof data === 'string' ? data : data?.path) || next
    toast.success('已保存，正在跳转到新地址…')
    // 整页跳转：新旧路径的后端路由与前端注入的 __ADMIN_PATH__ 都要重新加载才生效
    window.location.href = '/' + saved
  } catch (e) {
    toast.error(e?.message || '保存失败（后端可能尚未支持管理员路径）')
    saving.value = false
  }
}

onMounted(load)
</script>

<template>
  <div class="ap">
    <div class="ap-head">
      <h1 class="ch-page-title">管理员路径</h1>
      <Button variant="primary" size="sm" :loading="saving" :disabled="loading" @click="save">
        <Icon name="check" :size="16" /> 保存
      </Button>
    </div>

    <Card class="ap-card">
      <label class="ap-label">后台路径前缀</label>
      <Input v-model="path" mono placeholder="mypanel" :disabled="loading" data-test="admin-path-input" />
      <p class="ap-hint">
        当前访问地址形如 <code>/{{ path || 'admin' }}</code>。只能用字母、数字、连字符，长度 2-32，不能是
        <code>api</code>、<code>login</code> 等保留字。
      </p>

      <p class="ap-warn">
        <Badge variant="warning">注意</Badge>
        修改后旧路径立即失效，你会被跳到新地址重新登录。请记好新地址，别把自己锁在门外。
      </p>
    </Card>
  </div>
</template>

<style scoped>
.ap { display: flex; flex-direction: column; gap: var(--space-4); }
.ap-head { display: flex; align-items: flex-start; justify-content: space-between; gap: var(--space-4); }
.ap-card { max-width: 640px; }
.ap-label { display: block; font-size: var(--text-sm); font-weight: var(--font-medium); color: var(--text-secondary); margin-bottom: var(--space-1); }
.ap-hint { font-size: var(--text-xs); color: var(--text-muted); margin-top: var(--space-2); line-height: 1.6; }
.ap-hint code { padding: 0 4px; border-radius: var(--radius-sm); background: var(--bg-hover); font-size: var(--text-xs); }
.ap-warn { display: flex; align-items: flex-start; gap: var(--space-2); margin-top: var(--space-4); padding-top: var(--space-4); border-top: 1px solid var(--border-subtle); font-size: var(--text-sm); color: var(--text-secondary); line-height: 1.6; }
@media (max-width: 767px) {
  .ap-head { flex-direction: column; }
}
</style>
