<script setup>
import { computed } from 'vue'
import DocIcon from '@/components/user/docs/DocIcon.vue'
import { docIconAttrs } from '@/utils/tutorialDocs'

const props = defineProps({
  doc: { type: Object, default: () => ({}) },
  size: { type: [Number, String], default: 18 },
  colorful: { type: Boolean, default: false },
})

const attrs = computed(() => docIconAttrs(props.doc))
</script>

<template>
  <img
    v-if="attrs.src"
    class="doc-item-icon-img"
    :src="attrs.src"
    :width="size"
    :height="size"
    alt=""
    loading="lazy"
    decoding="async"
  />
  <DocIcon v-else :name="attrs.name" :size="size" :colorful="colorful" />
</template>

<style scoped>
.doc-item-icon-img {
  display: block;
  flex: 0 0 auto;
  border-radius: 4px;
  object-fit: contain;
}
</style>
