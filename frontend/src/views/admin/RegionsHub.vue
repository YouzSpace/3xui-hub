<script setup>
import { markRaw } from 'vue'
/**
 * 地区：分组与调度、节点搬迁记录、按节点设置流量倍率。
 *
 * 为什么收成一个页面：这 3 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import Migrations from '@/views/admin/Migrations.vue'
import NodeMultipliers from '@/views/admin/NodeMultipliers.vue'
import Regions from '@/views/admin/Regions.vue'

const tabs = [
  { key: 'regions', label: '分组调度', comp: markRaw(Regions) },
  { key: 'migrations', label: '迁移历史', comp: markRaw(Migrations) },
  { key: 'multiplier', label: '流量倍率', comp: markRaw(NodeMultipliers) },
]
</script>

<template>
  <AdminHub title="地区" :tabs="tabs" />
</template>
