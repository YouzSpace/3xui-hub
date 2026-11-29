<script setup>
import { markRaw } from 'vue'
/**
 * 系统设置：监控、审计、管理员、域名、支付、App、邮箱、Telegram、备份。
 *
 * 为什么收成一个页面：这 9 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import AppVersion from '@/views/admin/AppVersion.vue'
import AuditLogs from '@/views/admin/AuditLogs.vue'
import Backup from '@/views/admin/Backup.vue'
import Domains from '@/views/admin/Domains.vue'
import Email from '@/views/admin/Email.vue'
import Captcha from '@/views/admin/Captcha.vue'
import Payments from '@/views/admin/Payments.vue'
import Settings from '@/views/admin/Settings.vue'
import SystemStatus from '@/views/admin/SystemStatus.vue'
import TelegramBot from '@/views/admin/TelegramBot.vue'

const tabs = [
  { key: 'monitor', label: '系统监控', comp: markRaw(SystemStatus) },
  { key: 'audit', label: '操作审计', comp: markRaw(AuditLogs) },
  { key: 'admin', label: '管理员账户', comp: markRaw(Settings) },
  { key: 'domains', label: '域名', comp: markRaw(Domains) },
  { key: 'payments', label: '支付', comp: markRaw(Payments) },
  { key: 'app', label: 'App 版本', comp: markRaw(AppVersion) },
  { key: 'email', label: '邮箱', comp: markRaw(Email) },
  { key: 'captcha', label: '人机验证', comp: markRaw(Captcha) },
  { key: 'telegram', label: 'Telegram', comp: markRaw(TelegramBot) },
  { key: 'backup', label: '数据备份', comp: markRaw(Backup) },
]
</script>

<template>
  <AdminHub title="设置" :tabs="tabs" />
</template>
