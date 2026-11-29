<script setup>
import { markRaw } from 'vue'
/**
 * 站点运营：站点信息、主页与配色、公告、教程。
 *
 * 为什么收成一个页面：这 4 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import Announcement from '@/views/admin/Announcement.vue'
import Appearance from '@/views/admin/Appearance.vue'
import SiteSettings from '@/views/admin/SiteSettings.vue'
import Tutorials from '@/views/admin/Tutorials.vue'

const tabs = [
  { key: 'info', label: '网站信息', comp: markRaw(SiteSettings) },
  { key: 'appearance', label: '主页与配色', comp: markRaw(Appearance) },
  { key: 'announcement', label: '公告与联系', comp: markRaw(Announcement) },
  { key: 'tutorials', label: '教程', comp: markRaw(Tutorials) },
]
</script>

<template>
  <AdminHub title="站点" :tabs="tabs" />
</template>
