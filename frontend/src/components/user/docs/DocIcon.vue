<script setup>
import { computed } from 'vue'

const props = defineProps({
  name: { type: String, default: 'fileText' },
  size: { type: [Number, String], default: 18 },
  strokeWidth: { type: [Number, String], default: 1.8 },
  colorful: { type: Boolean, default: false },
})

const ICONS = {
  home: '<path d="M3 10.5 12 3l9 7.5"/><path d="M5 9.5V21h14V9.5M9 21v-6h6v6"/>',
  helpCircle: '<circle cx="12" cy="12" r="9"/><path d="M9.4 9a3 3 0 1 1 4.2 2.7c-.9.4-1.6 1.2-1.6 2.3M12 17h.01"/>',
  mapPin: '<path d="M20 10c0 5-8 12-8 12S4 15 4 10a8 8 0 1 1 16 0Z"/><circle cx="12" cy="10" r="2.5"/>',
  shieldCheck: '<path d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z"/><path d="m9 12 2 2 4-4"/>',
  compass: '<circle cx="12" cy="12" r="9"/><path d="m15.5 8.5-2 5-5 2 2-5 5-2Z"/>',
  globe: '<circle cx="12" cy="12" r="9"/><path d="M3 12h18M12 3a15 15 0 0 1 0 18 15 15 0 0 1 0-18Z"/>',
  wifi: '<path d="M5 12.5a10 10 0 0 1 14 0M8 16a5.5 5.5 0 0 1 8 0M10.5 19a2 2 0 0 1 3 0"/><circle cx="12" cy="21" r=".6" fill="currentColor" stroke="none"/>',
  bookOpen: '<path d="M2 4.5A2.5 2.5 0 0 1 4.5 2H11v18H4.5A2.5 2.5 0 0 0 2 22.5v-18ZM22 4.5A2.5 2.5 0 0 0 19.5 2H13v18h6.5a2.5 2.5 0 0 1 2.5 2.5v-18Z"/>',
  layers: '<path d="m12 2 9 5-9 5-9-5 9-5Z"/><path d="m3 12 9 5 9-5M3 17l9 5 9-5"/>',
  monitor: '<rect x="3" y="4" width="18" height="13" rx="2"/><path d="M8 21h8M12 17v4"/>',
  laptop: '<path d="M4 5h16v11H4z"/><path d="m2 19 2-3h16l2 3H2Z"/>',
  smartphone: '<rect x="6" y="2" width="12" height="20" rx="2"/><path d="M11 18h2"/>',
  terminal: '<path d="m4 17 6-5-6-5M12 19h8"/>',
  server: '<rect x="3" y="4" width="18" height="6" rx="2"/><rect x="3" y="14" width="18" height="6" rx="2"/><path d="M7 7h.01M7 17h.01"/>',
  settings: '<circle cx="12" cy="12" r="3"/><path d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1-2.8 2.8-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.6V21h-4v-.1a1.7 1.7 0 0 0-1-1.6 1.7 1.7 0 0 0-1.9.3l-.1.1L4.2 17l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.6-1H3v-4h.1a1.7 1.7 0 0 0 1.6-1 1.7 1.7 0 0 0-.3-1.9L4.2 7 7 4.2l.1.1a1.7 1.7 0 0 0 1.9.3A1.7 1.7 0 0 0 10 3V3h4v.1a1.7 1.7 0 0 0 1 1.6 1.7 1.7 0 0 0 1.9-.3l.1-.1L19.8 7l-.1.1a1.7 1.7 0 0 0-.3 1.9 1.7 1.7 0 0 0 1.6 1H21v4h-.1a1.7 1.7 0 0 0-1.5 1Z"/>',
  fileText: '<path d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8Z"/><path d="M14 2v6h6M8 13h8M8 17h5"/>',
  folder: '<path d="M3 6a2 2 0 0 1 2-2h5l2 2h7a2 2 0 0 1 2 2v10a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2Z"/>',
  route: '<circle cx="6" cy="19" r="3"/><circle cx="18" cy="5" r="3"/><path d="M9 19h4a4 4 0 0 0 0-8h-2a4 4 0 0 1 0-8h4"/>',
  alertTriangle: '<path d="M12 9v4M12 17h.01"/><path d="M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/>',
  user: '<circle cx="12" cy="8" r="4"/><path d="M4 21a8 8 0 0 1 16 0"/>',
  list: '<path d="M8 6h13M8 12h13M8 18h13M3 6h.01M3 12h.01M3 18h.01"/>',
  search: '<path d="m21 21-4.34-4.34"/><circle cx="11" cy="11" r="8"/>',
  sun: '<circle cx="12" cy="12" r="4"/><path d="M12 2v2M12 20v2M4.93 4.93l1.41 1.41M17.66 17.66l1.41 1.41M2 12h2M20 12h2M6.34 17.66l-1.41 1.41M19.07 4.93l-1.41 1.41"/>',
  moon: '<path d="M20.99 12.49a9 9 0 1 1-9.48-9.47 7 7 0 0 0 9.48 9.47Z"/>',
  chevronLeft: '<path d="m15 18-6-6 6-6"/>',
  chevronRight: '<path d="m9 18 6-6-6-6"/>',
  chevronDown: '<path d="m6 9 6 6 6-6"/>',
  menu: '<path d="M4 5h16M4 12h16M4 19h16"/>',
  x: '<path d="m18 6-12 12M6 6l12 12"/>',
  copy: '<rect x="8" y="8" width="13" height="13" rx="2"/><path d="M4 16c-1.1 0-2-.9-2-2V4c0-1.1.9-2 2-2h10c1.1 0 2 .9 2 2"/>',
  messageSquare: '<path d="M22 17a2 2 0 0 1-2 2H6.83a2 2 0 0 0-1.42.59l-2.2 2.2A.71.71 0 0 1 2 21.29V5a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2Z"/>',
  check: '<path d="m5 12 4 4L19 6"/>',
  plus: '<path d="M12 5v14M5 12h14"/>',
  trash: '<path d="M3 6h18M8 6V4h8v2M19 6l-1 15H6L5 6M10 11v5M14 11v5"/>',
  edit: '<path d="M12 20h9M16.5 3.5a2.12 2.12 0 0 1 3 3L8 18l-4 1 1-4Z"/>',
  grip: '<circle cx="9" cy="5" r="1" fill="currentColor" stroke="none"/><circle cx="15" cy="5" r="1" fill="currentColor" stroke="none"/><circle cx="9" cy="12" r="1" fill="currentColor" stroke="none"/><circle cx="15" cy="12" r="1" fill="currentColor" stroke="none"/><circle cx="9" cy="19" r="1" fill="currentColor" stroke="none"/><circle cx="15" cy="19" r="1" fill="currentColor" stroke="none"/>',
  eye: '<path d="M2 12s3.5-7 10-7 10 7 10 7-3.5 7-10 7S2 12 2 12Z"/><circle cx="12" cy="12" r="3"/>',
  save: '<path d="M19 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h11l5 5v11a2 2 0 0 1-2 2Z"/><path d="M7 3v6h8V3M7 21v-8h10v8"/>',
  externalLink: '<path d="M15 3h6v6M10 14 21 3M18 13v6a2 2 0 0 1-2 2H5a2 2 0 0 1-2-2V8a2 2 0 0 1 2-2h6"/>',
  arrowRight: '<path d="M5 12h14M13 6l6 6-6 6"/>',
  refresh: '<path d="M20 7v5h-5M4 17v-5h5"/><path d="M6.1 9A7 7 0 0 1 18.7 7M17.9 15A7 7 0 0 1 5.3 17"/>',
  bell: '<path d="M18 8a6 6 0 0 0-12 0c0 7-3 7-3 9h18c0-2-3-2-3-9M10 21h4"/>',
  panelLeft: '<rect x="3" y="4" width="18" height="16" rx="2"/><path d="M9 4v16"/>',
  tag: '<path d="M20 13 13 20l-9-9V4h7l9 9Z"/><circle cx="8" cy="8" r="1" fill="currentColor" stroke="none"/>',
  clock: '<circle cx="12" cy="12" r="9"/><path d="M12 7v5l3 2"/>',
  link: '<path d="M10 13a5 5 0 0 0 7.54.54l3-3a5 5 0 0 0-7.07-7.07l-1.72 1.71"/><path d="M14 11a5 5 0 0 0-7.54-.54l-3 3a5 5 0 0 0 7.07 7.07l1.71-1.71"/>',
  code: '<path d="m8 9-4 3 4 3M16 9l4 3-4 3M14 5l-4 14"/>',
  lock: '<rect x="4" y="11" width="16" height="10" rx="2"/><path d="M8 11V7a4 4 0 0 1 8 0v4"/>',
  logOut: '<path d="M9 21H5a2 2 0 0 1-2-2V5a2 2 0 0 1 2-2h4M16 17l5-5-5-5M21 12H9"/>',
}

/**
 * 语义图标使用参考站同类的多色小图标；搜索、主题、箭头等工具图标
 * 继续走单色描边，避免整页色彩过重。
 */
const COLORFUL_ICONS = {
  home: `
    <path fill="#60A5FA" d="M4 10.5V20a1.5 1.5 0 0 0 1.5 1.5h13A1.5 1.5 0 0 0 20 20v-9.5L12 4.2 4 10.5Z"/>
    <path fill="#F59E0B" d="M9.75 21.5v-6.25a1.25 1.25 0 0 1 1.25-1.25h2a1.25 1.25 0 0 1 1.25 1.25v6.25h-4.5Z"/>
    <path fill="#0D74CE" d="M12 2.5a1.2 1.2 0 0 1 .78.29l9.2 7.65a1 1 0 1 1-1.28 1.54L12 4.74l-8.7 7.24a1 1 0 1 1-1.28-1.54l9.2-7.65A1.2 1.2 0 0 1 12 2.5Z"/>
  `,
  helpCircle: `
    <circle cx="12" cy="12" r="9.5" fill="#0D74CE"/>
    <path d="M9.4 9a3 3 0 1 1 4.2 2.7c-.9.4-1.6 1.2-1.6 2.3M12 17h.01" fill="none" stroke="#fff" stroke-width="1.8" stroke-linecap="round"/>
    <circle cx="18.8" cy="5.2" r="2.2" fill="#F59E0B" stroke="#fff" stroke-width="1.1"/>
  `,
  shieldCheck: `
    <path fill="#0E9F6E" d="M12 22s8-4 8-10V5l-8-3-8 3v7c0 6 8 10 8 10Z"/>
    <path fill="#0B7A55" d="M12 2 4 5v1.2l8 3.1 8-3.1V5l-8-3Z" opacity=".45"/>
    <path d="m8.6 11.8 2.2 2.2 4.6-4.8" fill="none" stroke="#FDE047" stroke-width="2" stroke-linecap="round" stroke-linejoin="round"/>
  `,
  compass: `
    <circle cx="12" cy="12" r="9.5" fill="#0D74CE"/>
    <path d="M12 2.5a9.5 9.5 0 0 1 0 19" fill="#0E9F6E" opacity=".28"/>
    <path d="m15.9 8.1-2.2 5.6-5.6 2.2 2.2-5.6 5.6-2.2Z" fill="#fff"/>
    <path d="m15.9 8.1-2.2 5.6-5.6 2.2 2.2-5.6 5.6-2.2Z" fill="#FDE047" opacity=".72"/>
    <circle cx="12" cy="12" r="1.35" fill="#0D74CE"/>
  `,
  bookOpen: `
    <path fill="#14B8A6" d="M2.5 5.5A1.5 1.5 0 0 1 4 4h4.5A3.5 3.5 0 0 1 12 7.5V20a2.5 2.5 0 0 0-2.5-2.5H4a1.5 1.5 0 0 1-1.5-1.5V5.5Z"/>
    <path fill="#0D74CE" d="M21.5 5.5A1.5 1.5 0 0 0 20 4h-4.5A3.5 3.5 0 0 0 12 7.5V20a2.5 2.5 0 0 1 2.5-2.5H20a1.5 1.5 0 0 0 1.5-1.5V5.5Z"/>
    <path d="M5.5 8.5H9M5.5 11.5H9M15 8.5h3.5M15 11.5h3.5" stroke="#fff" stroke-width="1.35" stroke-linecap="round"/>
  `,
  folder: `
    <path fill="#22B8CF" d="M3 6.5A2.5 2.5 0 0 1 5.5 4H10l2 2h6.5A2.5 2.5 0 0 1 21 8.5v9A2.5 2.5 0 0 1 18.5 20h-13A2.5 2.5 0 0 1 3 17.5v-11Z"/>
    <path fill="#0D74CE" d="M3 9h18v1.2H3z" opacity=".35"/>
    <path d="M7 13h6" stroke="#fff" stroke-width="1.5" stroke-linecap="round" opacity=".9"/>
  `,
  monitor: `
    <rect x="2" y="3" width="9.3" height="8.3" rx="1" fill="#F25022"/>
    <rect x="12.7" y="3" width="9.3" height="8.3" rx="1" fill="#7FBA00"/>
    <rect x="2" y="12.7" width="9.3" height="8.3" rx="1" fill="#00A4EF"/>
    <rect x="12.7" y="12.7" width="9.3" height="8.3" rx="1" fill="#FFB900"/>
  `,
  laptop: `
    <rect x="4" y="4" width="16" height="11" rx="1.8" fill="#64748B"/>
    <rect x="5.5" y="5.5" width="13" height="8" rx="1" fill="#BAE6FD"/>
    <path fill="#94A3B8" d="M2 17.5h20l-2 2H4l-2-2Z"/>
    <path d="M10 19h4" stroke="#475569" stroke-width="1.2" stroke-linecap="round"/>
  `,
  smartphone: `
    <rect x="6" y="2" width="12" height="20" rx="2.4" fill="#0E9F6E"/>
    <rect x="7.4" y="3.6" width="9.2" height="15" rx="1.2" fill="#D1FAE5"/>
    <circle cx="12" cy="20" r=".85" fill="#065F46"/>
    <path d="M9 7h6M9 10h4" stroke="#0E9F6E" stroke-width="1.2" stroke-linecap="round"/>
  `,
  layers: `
    <path fill="#8B5CF6" d="m12 2.2 9 4.9-9 4.9-9-4.9 9-4.9Z"/>
    <path fill="#22B8CF" d="m3 12 9 4.9 9-4.9-2.1-1.1-6.9 3.7-6.9-3.7L3 12Z"/>
    <path fill="#0D74CE" d="m3 16.7 9 4.9 9-4.9-2.1-1.1-6.9 3.7-6.9-3.7-2.1 1.1Z"/>
  `,
  terminal: `
    <rect x="2.5" y="3.5" width="19" height="17" rx="2.4" fill="#1F2937"/>
    <path d="m6 9 3.5 3L6 15" fill="none" stroke="#4ADE80" stroke-width="1.7" stroke-linecap="round" stroke-linejoin="round"/>
    <path d="M12 15h5.5" stroke="#FDE047" stroke-width="1.7" stroke-linecap="round"/>
  `,
  globe: `
    <circle cx="12" cy="12" r="9.5" fill="#0D74CE"/>
    <path d="M12 2.5c3 3.4 3 15.6 0 19M2.5 12h19" fill="none" stroke="#BAE6FD" stroke-width="1.25"/>
    <path d="M4.2 7.1c4.6 2 11 2 15.6 0M4.2 16.9c4.6-2 11-2 15.6 0" fill="none" stroke="#0E9F6E" stroke-width="1.4" stroke-linecap="round"/>
  `,
  server: `
    <rect x="3" y="3.5" width="18" height="6.5" rx="1.8" fill="#0D74CE"/>
    <rect x="3" y="14" width="18" height="6.5" rx="1.8" fill="#14B8A6"/>
    <circle cx="7" cy="6.75" r="1" fill="#FDE047"/>
    <circle cx="7" cy="17.25" r="1" fill="#FDE047"/>
    <path d="M11 6.75h6M11 17.25h6" stroke="#fff" stroke-width="1.3" stroke-linecap="round" opacity=".8"/>
  `,
  wifi: `
    <path d="M2.5 8.3a14 14 0 0 1 19 0" fill="none" stroke="#0D74CE" stroke-width="2.2" stroke-linecap="round"/>
    <path d="M5.8 12a9 9 0 0 1 12.4 0" fill="none" stroke="#14B8A6" stroke-width="2.2" stroke-linecap="round"/>
    <path d="M9 15.6a4.2 4.2 0 0 1 6 0" fill="none" stroke="#F59E0B" stroke-width="2.2" stroke-linecap="round"/>
    <circle cx="12" cy="19.2" r="1.3" fill="#0D74CE"/>
  `,
  route: `
    <circle cx="6" cy="19" r="3" fill="#8B5CF6"/>
    <circle cx="18" cy="5" r="3" fill="#14B8A6"/>
    <path d="M9 19h4a4 4 0 0 0 0-8h-2a4 4 0 0 1 0-8h4" fill="none" stroke="#0D74CE" stroke-width="1.8" stroke-linecap="round"/>
  `,
  settings: `
    <path fill="#64748B" d="M19.4 15a1.7 1.7 0 0 0 .3 1.9l.1.1-2.8 2.8-.1-.1a1.7 1.7 0 0 0-1.9-.3 1.7 1.7 0 0 0-1 1.6V21h-4v-.1a1.7 1.7 0 0 0-1-1.6 1.7 1.7 0 0 0-1.9.3l-.1.1L4.2 17l.1-.1a1.7 1.7 0 0 0 .3-1.9 1.7 1.7 0 0 0-1.6-1H3v-4h.1a1.7 1.7 0 0 0 1.6-1 1.7 1.7 0 0 0-.3-1.9L4.2 7 7 4.2l.1.1a1.7 1.7 0 0 0 1.9.3A1.7 1.7 0 0 0 10 3V3h4v.1a1.7 1.7 0 0 0 1 1.6 1.7 1.7 0 0 0 1.9-.3l.1-.1L19.8 7l-.1.1a1.7 1.7 0 0 0-.3 1.9 1.7 1.7 0 0 0 1.6 1H21v4h-.1a1.7 1.7 0 0 0-1.5 1Z"/>
    <circle cx="12" cy="12" r="3" fill="#E2E8F0"/>
  `,
  fileText: `
    <path fill="#0D74CE" d="M14 2H6a2 2 0 0 0-2 2v16a2 2 0 0 0 2 2h12a2 2 0 0 0 2-2V8l-6-6Z"/>
    <path fill="#60A5FA" d="M14 2v6h6L14 2Z"/>
    <path d="M8 13h8M8 17h5" stroke="#fff" stroke-width="1.4" stroke-linecap="round" opacity=".9"/>
  `,
  user: `
    <circle cx="12" cy="8" r="4" fill="#0D74CE"/>
    <path fill="#60A5FA" d="M4 21a8 8 0 0 1 16 0H4Z"/>
  `,
  list: `
    <path d="M8 6h13M8 12h13M8 18h13" stroke="#64748B" stroke-width="1.8" stroke-linecap="round"/>
    <circle cx="3.5" cy="6" r="1.3" fill="#0D74CE"/>
    <circle cx="3.5" cy="12" r="1.3" fill="#14B8A6"/>
    <circle cx="3.5" cy="18" r="1.3" fill="#F59E0B"/>
  `,
  tag: `
    <path fill="#F59E0B" d="M20 13 13 20l-9-9V4h7l9 9Z"/>
    <circle cx="8" cy="8" r="1.35" fill="#fff"/>
  `,
  alertTriangle: `
    <path fill="#F59E0B" d="M10.3 3.9 2.4 18a2 2 0 0 0 1.7 3h15.8a2 2 0 0 0 1.7-3L13.7 3.9a2 2 0 0 0-3.4 0Z"/>
    <path d="M12 9v4M12 17h.01" stroke="#fff" stroke-width="1.8" stroke-linecap="round"/>
  `,
  lock: `
    <rect x="4" y="10.5" width="16" height="10.5" rx="2" fill="#0E9F6E"/>
    <path d="M8 10.5V7a4 4 0 0 1 8 0v3.5" fill="none" stroke="#0B7A55" stroke-width="2"/>
    <circle cx="12" cy="15.5" r="1.3" fill="#FDE047"/>
  `,
  messageSquare: `
    <path fill="#0D74CE" d="M22 17a2 2 0 0 1-2 2H6.83a2 2 0 0 0-1.42.59l-2.2 2.2A.71.71 0 0 1 2 21.29V5a2 2 0 0 1 2-2h16a2 2 0 0 1 2 2Z"/>
    <path d="M7 9h10M7 13h6" stroke="#fff" stroke-width="1.4" stroke-linecap="round" opacity=".9"/>
  `,
  clock: `
    <circle cx="12" cy="12" r="9" fill="#0D74CE"/>
    <path d="M12 7v5l3.5 2" fill="none" stroke="#fff" stroke-width="1.8" stroke-linecap="round" stroke-linejoin="round"/>
  `,
}

const markup = computed(() => ICONS[props.name] || ICONS.fileText)
const colorfulMarkup = computed(() => COLORFUL_ICONS[props.name] || '')
const hasColorful = computed(() => props.colorful && !!colorfulMarkup.value)
</script>

<template>
  <svg
    v-if="hasColorful"
    class="doc-icon doc-icon--colorful"
    :width="size"
    :height="size"
    viewBox="0 0 24 24"
    fill="none"
    aria-hidden="true"
    v-html="colorfulMarkup"
  />
  <svg
    v-else
    class="doc-icon"
    :width="size"
    :height="size"
    viewBox="0 0 24 24"
    fill="none"
    stroke="currentColor"
    :stroke-width="strokeWidth"
    stroke-linecap="round"
    stroke-linejoin="round"
    aria-hidden="true"
    v-html="markup"
  />
</template>
