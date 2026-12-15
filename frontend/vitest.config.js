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
    // 单用例 20s（默认 5s）、并行 worker 限 4（默认按 CPU 核数开满）。
    // jsdom 环境创建本身就贵（整套跑下来 environment 累计 200s+），核数开满时
    // Dashboard / NodeMonitor 这类重组件 mount 的用例会被挤到超时——是环境慢，
    // 不是断言失败。两者一起调，保证 make test 在跑完 Go 全量单测后的机器上稳定。
    testTimeout: 30000,
    minWorkers: 1,
    maxWorkers: 2,
  },
})
