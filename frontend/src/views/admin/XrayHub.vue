<script setup>
import { markRaw } from 'vue'
/**
 * Xray：入站/出站/路由/WARP/配置模板、Geo 数据、TLS 证书。
 *
 * 为什么收成一个页面：这 3 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import Certificates from '@/views/admin/Certificates.vue'
import Geodata from '@/views/admin/Geodata.vue'
import XrayAdvanced from '@/views/admin/XrayAdvanced.vue'

const tabs = [
  { key: 'advanced', label: '高级配置', comp: markRaw(XrayAdvanced) },
  { key: 'geodata', label: 'Geo 数据', comp: markRaw(Geodata) },
  { key: 'certificates', label: '证书管理', comp: markRaw(Certificates) },
]
</script>

<template>
  <AdminHub title="Xray" :tabs="tabs" />
</template>
