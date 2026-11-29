import { defineConfig } from 'vitest/config'
import vue from '@vitejs/plugin-vue'
import path from 'node:path'
import { fileURLToPath } from 'node:url'

export default defineConfig({
  plugins: [vue()],
  // 静态资源与生产一致：/images/xxx 由 public/ 直接提供。
  // 不设这一项时 vite 会把模板里的 <img src="/images/clash.png"> 当模块去解析，
  // 报 “file:///images/clash.png” 不是绝对路径，订阅配置页因此挂不进测试。
  publicDir: path.resolve(path.dirname(fileURLToPath(import.meta.url)), 'public'),
  resolve: {
    alias: {
      '@': path.resolve(path.dirname(fileURLToPath(import.meta.url)), 'src'),
      // public/ 下的静态资源（模板里写 /images/xxx）在测试里也要能解析成真实文件
      '/images': path.resolve(path.dirname(fileURLToPath(import.meta.url)), 'public/images'),
    },
  },
  test: {
    environment: 'jsdom',
    globals: true,
    // 见 vitest.setup.js：Node 22+ 自带的 localStorage 全局会盖住 jsdom 的
    setupFiles: ['./vitest.setup.js'],
  },
})
