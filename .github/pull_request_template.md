# PR 模板 / Pull Request template
#
# 目的：让每个 PR 在打开时就带上「为什么改、改了什么、怎么验证的」，
# 评审者不用靠猜。GitHub 官方审核实践里这一条叫 "Provide context and guidance"。

## 改了什么 / What changed

<!-- 一段话说清。多个不相关的改动请拆成多个 PR。 -->

## 为什么 / Why

<!-- 解决什么问题？关联的 issue：Fixes #123 -->

## 影响范围 / Impact

<!-- 逐项勾选，没有就留空 -->

- [ ] 数据库结构变更（`schema.go` 的 `ensureSchema` 幂等语句）
- [ ] 后端 API 变更（新增/修改/删除端点）
- [ ] 前端页面或交互变更
- [ ] 安装 / 升级 / 卸载脚本（`3hub`、`install.sh`、`uninstall.sh`）
- [ ] 节点 agent（`agent/`）
- [ ] CI / 构建 / 发布流程
- [ ] **破坏性变更**（老用户升级后功能消失或行为改变，需要在下方说明）

**老用户升级路径**：<!-- 新增列/表是否幂等？配置项是否有默认值？不填视为「无需迁移」 -->

## 怎么验证的 / How verified

<!-- 贴真实命令与输出，不要只写「测试通过」 -->

```bash
# 例：
# cd server && go build ./... && go vet ./... && go test ./... -count=1
```

- [ ] `make verify` 通过
- [ ] `cd server && go vet ./...` 通过
- [ ] `cd agent && go build ./... && go test ./...` 通过
- [ ] 起服务实测过相关端点（贴 curl 输出）
- [ ] 真机跑过升级路径（涉及 `schema` / 安装脚本时必做）

## 自查清单 / Self-review

<!-- GitHub 官方实践：提交前自己先读一遍 diff -->

- [ ] 通读过自己的 diff，没有误提交的调试代码 / 临时文件
- [ ] 新增的配置项都有默认值（老部署不配也能跑）
- [ ] 没有把「顺手重构」和「修 bug」混在同一个 PR
- [ ] 涉及删除功能时，已在「破坏性变更」里写明并说明理由
