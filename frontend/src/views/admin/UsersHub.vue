<script setup>
import { markRaw } from 'vue'
/**
 * 用户域：账号列表、余额与调账、邀请返佣、折扣码与余额码。
 *
 * 为什么收成一个页面：这 4 块原本各占一个侧栏菜单项，加上别的分组一共 29 项，
 * 侧栏挤在一起反而找不到。收进 tab 后侧栏只剩 9 项，层级只有一层。
 * 旧路径（如 /admin/{旧路径}）在 router 里重定向到对应的 ?tab=，收藏夹不会 404。
 */
import AdminHub from '@/components/admin/AdminHub.vue'
import Balance from '@/views/admin/Balance.vue'
import Codes from '@/views/admin/Codes.vue'
import Invite from '@/views/admin/Invite.vue'
import Users from '@/views/admin/Users.vue'

const tabs = [
  { key: 'users', label: '用户', comp: markRaw(Users) },
  { key: 'balance', label: '余额', comp: markRaw(Balance) },
  { key: 'invite', label: '邀请机制', comp: markRaw(Invite) },
  { key: 'codes', label: '码管理', comp: markRaw(Codes) },
]
</script>

<template>
  <AdminHub title="用户" :tabs="tabs" />
</template>
