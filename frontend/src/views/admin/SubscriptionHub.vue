<script setup>
import { markRaw } from 'vue'
/**
 * 订阅域：套餐、订单、上游机场、订阅格式与模板。
 *
 * 为什么收成一个页面：这 4 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import Orders from '@/views/admin/Orders.vue'
import Plans from '@/views/admin/Plans.vue'
import SubscriptionSettings from '@/views/admin/SubscriptionSettings.vue'
import SubRelay from '@/views/admin/SubRelay.vue'
import ThirdParty from '@/views/admin/ThirdParty.vue'

const tabs = [
  { key: 'plans', label: '套餐', comp: markRaw(Plans) },
  { key: 'orders', label: '订单', comp: markRaw(Orders) },
  { key: 'third-party', label: '第三方机场', comp: markRaw(ThirdParty) },
  { key: 'settings', label: '订阅配置', comp: markRaw(SubscriptionSettings) },
  { key: 'relay', label: '前置入口', comp: markRaw(SubRelay) },
]
</script>

<template>
  <AdminHub title="订阅" :tabs="tabs" />
</template>
