# pi-go 验证目录

所有验证放在这里；业务群聊监测只占一个子目录，不是 SDK 的功能边界。

| 路径 | 验证内容 |
| --- | --- |
| loop | 可替换 Loop、步骤顺序/恢复、版本、限额、消息边界与状态隔离；[验证记录](loop/验证记录.md) |
| runtime / prototype | 状态、错误、Hooks、复制、提交与恢复故障 |
| contracts | 可复用 State/Admin/Session/Context/ToolResults/Enterprise 契约 |
| context / resources / enterprise / tools | 长上下文、资源、附件、审批、预算、事件、并行 |
| adapters/gormstore | SQLite/PostgreSQL/MySQL 同一契约，SQLite 事务触发器故障 |
| recovery（独立模块） | 三 SQL、多真实子进程、工具三个宕机位置 |
| adapters/chatcompletions | DeepSeek/Mistral HTTP/SSE/媒体/用量，live 显式开启 |
| adapters/mcphttp | 初始化、分页、Scope、SSE 恢复、取消/清理，live 显式开启 |
| adapters/jsonschema | Draft2020、精度、隔离、已知参数拒绝 |
| adapters/cloudstore | 官方 AWS/OSS SDK 对本地 TLS；云 bucket live 显式开启 |
| adapters/otel | 真实 OTel SDK 内存 exporter/manual reader |
| check | 顺序检查全部模块（P9 基线 15 个，当前加入聊天测试台和教程工程后 17 个）：race、vet、临时 GOBIN install |
| releasecheck | 本地 Go proxy、独立缓存中的干净 go get 与 SQLite 重开恢复 |
| performance | 合成纯 SDK 并发/长 Session 测量，不访问真实模型 |
| usage | 公开 API 最小示例 |
| tutorial（独立模块） | 详细教程配套：业务工具、内存/SQLite、ContextBuilder、Hook 副本、审批、Loop SQLite 重开与 Resume |
| activitymonitor / fixtures / replay | 群聊业务验证与合成消息；回放是独立模块 |
| deepseek | 旧原型验证夹具，正式入口已迁往 adapters/chatcompletions |

## 一次运行全部

在仓库根目录：

```sh
go run ./tests/check
```

根 go test ./... 不会进入嵌套模块。PI_GO_GO 可指定 Go 二进制路径；所有数据库测试顺序运行，不能把两个清表夹具并行指向同一个库。

PostgreSQL/MySQL 通过 PI_GO_POSTGRES_DSN / PI_GO_MYSQL_DSN 开启，必须是可丢弃测试库：夹具清空 pi_go_runs/pi_go_sessions。SQLite 默认在测试临时目录，不碰宿主业务数据库。

真实服务有单独开关，默认跳过：DEEPSEEK_LIVE、MISTRAL_LIVE、MCP_LIVE、CLOUD_LIVE。具体凭据/地址/模型/专用 bucket 配置见适配器 README；不能把本地模拟服务算成这些 live 服务通过。

阶段记录 P0–P8 是当时的验证快照；最终版本与支持边界以 [P9](P9验证记录.md)、[全模块日志](全模块验收.log) 和 [性能 JSON](性能实测.json) 为准。群聊业务说明见 [activitymonitor](activitymonitor/README.md)。

## 聊天测试台（新增）

[chatagent/README.md](chatagent/README.md)：在 `tests/chatagent` 执行 `go run .`，访问 http://127.0.0.1:8088。提供 DeepSeek 聊天、浏览器搜索/网页读取、汇率换算和实时执行链路；独立模块，验证与源码均在 tests 内。

5000 会话突发并发压测：[程序与复现方式](tutorial/load5000/README.md)、[实测数据](tutorial/load5000/results)。
