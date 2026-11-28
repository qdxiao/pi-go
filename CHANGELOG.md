# 变更记录

## 工作区更新（尚未重新打候选包）

- 新增可替换 Loop、DefaultLoop、版本化 StepExecutor、自定义状态与步骤检查点；模型文本可作为中间结果，支持显式完成和 Yield。Snapshot 升为 7，保留旧格式升级与默认行为；增加步骤持久事件、恢复/SQL 测试和运行示例。

- 重写 SDK 详细使用教程，覆盖编排、自定义接口和宿主接入；新增 `tests/tutorial` 可运行工程及两 Agent 宿主工作流示例，验证内存/SQLite、上下文边界、权限与审批恢复。

- 新增 tests/chatagent：DeepSeek 聊天前端、网页搜索/读取、汇率转换与实时执行链路，已做真实模型联调。
- 修复 JSON 存储序列化造成 RawMessage 空白/HTML 转义差异被误判为历史篡改；同步固定审批参数指纹及工具 Schema 比较，新增 SQLite 回归。
- 测试台直接通过本地 replace 使用当前源码；此前 releases/v1.0.0-rc.1 是 P9 历史包，尚不包含这批更新。

## v1.0.0-rc.1（2026-11-01，本地候选）

- 标准库核心、Scope/元数据/深拷贝、具名状态/错误、Hooks。
- 独占 lease/CAS/fence、Run 管理与显式终止、未知工具结果恢复；GORM SQLite/MySQL/PostgreSQL。
- Session、不可变 Entry、分支、持久 follow-up/steer、原子投影。
- 固定 PreparedContext、裁剪/压缩与显式记忆。
- 正式 DeepSeek/Mistral SSE/工具分片/推理/媒体/用量模块。
- 工具注册、版本、JSON Schema、按工具限制、受控并行与 result_ready；远端 MCP HTTP。
- Manifest、AGENTS/Skill/模板、哈希与版本、流式附件、S3/OSS。
- 持久审批、预算/报价、原子事件和重放、导出脱敏/保留删除、slog/OTel。
- 全模块验证器、三种真实 SQL 的多进程故障矩阵、干净项目 go get、本地模块 proxy、入口示例和性能记录。

当前为本地候选，不是已发布的正式 v1.0.0。远程模型/MCP/对象存储及托管 CI 尚未执行，模块路径为用户选择保留的占位。

格式：Snapshot 6 / Message 2 / Session 1 / Manifest 1 / DurableEvent 1 / GORM Schema 2。迁移与不支持项见 docs/迁移与发布.md。
