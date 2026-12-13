# 第三方组件与许可声明

本项目部分代码与资源来源于以下第三方开源项目，谨此致谢并保留其版权声明。

## 节点监控 · 地球可视化

- **来源**：[komari-theme-aero](https://github.com/biliblihuorong/komari-theme-aero)
- **许可**：MIT License，Copyright (c) 2026 Shell (biliblihuorong)
- **使用范围**：前端「节点地区」地球的绘制实现参考并移植自该主题的 `globe.js`
  （正交投影、陆地点阵渲染、拖拽 / 点击交互与在线脉冲动画），已按本项目组件体系
  重写封装为 `frontend/src/components/admin/NodeGlobe.vue` 与 `frontend/src/utils/globe.js`，
  配色改为本项目设计 token。

## 地图数据

- `frontend/src/assets/earth.json`（陆地点阵与地区中心坐标）基于
  [Natural Earth](https://www.naturalearthdata.com/) 数据（公有领域，无需署名）。

## 人机验证 · Cap

- **来源**：[Cap](https://github.com/tiagorangel1/cap)（`@cap.js/widget@0.1.66`、
  `@cap.js/wasm@0.0.8`）
- **许可**：Apache License 2.0，Copyright 2025 Tiago
- **使用范围**：前端自托管人机验证 widget，资源随面板分发到 `frontend/public/vendor/`：
  `cap.min.js`、`cap_wasm_bg.wasm`、`hashwx.wasm`。许可证全文见
  `frontend/public/vendor/LICENSE.cap.txt`。

## 数据解压 · pako

- **来源**：[pako](https://github.com/nodeca/pako)（`pako@2.1.0`）
- **许可**：(MIT AND Zlib)，Copyright (C) 2014-2017 by Vitaly Puzrin and Andrei Tuputcyn
- **使用范围**：Cap 在浏览器缺少 `DecompressionStream` 时的解压回退，自托管为
  `frontend/public/vendor/pako_inflate.min.js`，许可证全文见
  `frontend/public/vendor/LICENSE.pako.txt`。
