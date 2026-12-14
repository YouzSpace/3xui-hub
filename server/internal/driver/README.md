# 驱动层（xray）

逐条对齐 `backend/app/Drivers/**`。**不含 payment 驱动**（P7 负责）。

3x-ui 面板驱动已随兼容层移除，节点统一走裸内核 agent。

## 包结构

```
internal/driver/
├── xray/                xray 裸内核节点
│   ├── config.go        全量 config 渲染（入站/clients/policy）
│   ├── routing.go       出站/路由渲染
│   ├── subscription.go  订阅 URI 生成 + serverNameFor / sameSite
│   ├── relay.go         中转出站决策与组装
│   ├── reality.go       X25519 密钥对 / shortId / 私钥推公钥
│   ├── targets.go       Reality 目标候选目录
│   ├── warp.go          Cloudflare WARP 注册 + wireguard 出站
│   ├── driver.go        xray 驱动（指令队列 + 心跳健康检查）
│   └── testdata/        gen_golden.php + golden_xray.json
└── internal/            仅 driver 下可引用
    ├── panel/           驱动契约与能力常量（对齐 Capability / PanelDriverInterface）
    ├── phpjson/         三套 PHP json_encode 口径 + 保序解析
    ├── phpval/          PHP 标量语义（(int)/(string)/empty()/?? ）+ rawurlencode
    └── secrets/         Laravel 密文字段解密（严格 / 宽松两套失败口径）
```

`internal/` 放共享小包而不是复制：驱动层最容易写歪的就是「散落的隐式类型转换」，
统一入口后调用点只写「我在复刻哪条 PHP 语义」。

## 验收方式

对拍基准全部由**真实 PHP 实现**产出，不是 Go 自转圈：

| 夹具 | 生成器 | 对拍内容 |
|---|---|---|
| `xray/testdata/golden_xray.json` | `gen_golden.php`（临时 SQLite，跑完即删） | config 逐字节、ETag、订阅 URI、adu 载荷、reality 推导、中转出站、WARP 出站 |
| `internal/secrets/testdata/fixtures.json` | `gen_fixtures.php` | 真实 `Crypt::encryptString` 密文 → Go 解密 |

重新生成（PHP 侧改动后）：

```bash
php server/internal/driver/xray/testdata/gen_golden.php
php server/internal/driver/internal/secrets/testdata/gen_fixtures.php
cd server && go test ./internal/driver/... -v
```

## 与 PHP 的有意差异（逐条写清理由）

1. **JSON 键序**：PHP 的 `json_encode` 按插入顺序输出；Go 的 map 无法保序。
   `phpjson.Object/Array` 用有序切片复刻插入顺序，config 渲染**逐字节对齐**
   （转义口径由 `phpjson` 单测锁死，golden 对拍见上表）。
2. **xray 驱动不持有数据库连接**：所有输入通过 `Source` 接口传入，便于单测；
   落库/行锁/`bumpXrayConfigVersion` 留在业务层（P6/P8b）。
3. **WARP 的 secretKey**：PHP 把它塞进 outbound settings 再在落库时抽出来加密；
   Go 的 `WarpSettings()` 把「可公开 settings」与「需加密私钥」分开返回，
   避免误把明文写进 `secret_key` 列。

## 已知风险（需要业务层/后续阶段处理）

1. **`fingerprint()` 未在驱动层复刻**
   它用 MySQL 专属函数（`CRC32`/`CONCAT_WS`/`DATE_FORMAT`），且已由 P4
   `internal/nodeapi` 按 MySQL 夹具对拍过；驱动层只提供 `Render`/`ETag`。
   若后续在驱动层新增指纹计算，必须与本包 `RenderJSON` 的输出保持同源。

2. **`ss`（shadowsocks）入站不经用户级指令通道**
   `adu/rmu` 与订阅链接都按「用户协议 == 入站协议」过滤且排除 `shadowsocks`
   （单凭据模式）。业务层建号时不要指望给 ss 入站下发 adu。

3. **`adu` 载荷必须带该入站已有的中转凭据**
   `ADUInboundFragment(ib, user, relayClients, key)` 的第三个参数传空会让一次建号
   把中转凭据从内核里抹掉（PHP 的 `renderInbound` 无条件追加）。
   `Source.RelayClients()` 必须实现（驱动已按此调用）。

4. **节点凭据解密入口**
   - xray：`xray.NodeSecret(driverConfigRaw, appKey)`（宽松口径，明文原样返回，
     对齐 `Node::nodeSecret()` / `NodeWarpAccount`）；`Render`/`RenderJSON` 内部
     解密 `reality_private_key` 与 `secret_key`，调用方只需传 `appKey`。
   - **不要在各业务模块自己解**：失败口径分叉是排查噩梦。
