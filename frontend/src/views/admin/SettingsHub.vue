<script setup>
import { markRaw } from 'vue'
/**
 * 系统设置：监控、审计、管理员、安全、域名、支付、App、邮箱、Telegram、备份。
 *
 * 为什么收成一个页面：这些块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 *
 * 「安全」把原「人机验证」tab 与从邮箱页搬出的限流规则、管理员路径收在一起，
 * 由 SecurityHub 再分二级 tab（?tab= 由它自己维护）。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import AppVersion from '@/views/admin/AppVersion.vue'
import AuditLogs from '@/views/admin/AuditLogs.vue'
import Backup from '@/views/admin/Backup.vue'
import Domains from '@/views/admin/Domains.vue'
import Email from '@/views/admin/Email.vue'
import Payments from '@/views/admin/Payments.vue'
import SecurityHub from '@/views/admin/SecurityHub.vue'
import Settings from '@/views/admin/Settings.vue'
import SystemStatus from '@/views/admin/SystemStatus.vue'
import TelegramBot from '@/views/admin/TelegramBot.vue'

const tabs = [
  { key: 'monitor', label: '系统监控', comp: markRaw(SystemStatus) },
  { key: 'audit', label: '操作审计', comp: markRaw(AuditLogs) },
  { key: 'admin', label: '管理员账户', comp: markRaw(Settings) },
  { key: 'security', label: '安全', comp: markRaw(SecurityHub) },
  { key: 'domains', label: '域名', comp: markRaw(Domains) },
  { key: 'payments', label: '支付', comp: markRaw(Payments) },
  { key: 'app', label: 'App 版本', comp: markRaw(AppVersion) },
  { key: 'email', label: '邮箱', comp: markRaw(Email) },
  { key: 'telegram', label: 'Telegram', comp: markRaw(TelegramBot) },
  { key: 'backup', label: '数据备份', comp: markRaw(Backup) },
]
</script>

<template>
  <AdminHub title="设置" :tabs="tabs" />
</template>
