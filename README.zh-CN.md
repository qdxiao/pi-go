# pi-go

面向云端和企业宿主的 Go Agent 编排 SDK。入口、身份、存储、模型、工具和部署由宿主决定；核心只依赖标准库。

当前为首次公开发布候选版，模块路径为 `github.com/qdxiao/pi-go`。此前本地验收记录与外部未测项见 [P9 验证记录](tests/P9验证记录.md)，不代表真实云服务全部通过认证。

## 能力

- Run/Resume、取消与显式终止，独占执行权、CAS、未知工具结果恢复。
- Session/不可变历史/分支、持久 follow-up/steer、上下文裁剪与压缩。
- 状态、长期记忆、资源、附件全部经 interface 注入；内存参考实现可替换。
- Function callback 工具、Schema 校验、固定版本、受控并行和远端 MCP。
- DeepSeek/Mistral 正式可选适配器，SSE、工具参数分片、推理回传、用量与媒体转换。
- 资源清单、AGENTS.md/Skills/提示词、固定版本与 SHA256、S3/OSS 流式附件。
- 持久审批、次数/时间/Token/宿主报价预算、原子事件及重放、脱敏、slog/OTel、保留删除。

SDK 不启动 HTTP 服务、队列或 worker，不内置 shell、文件操作、代码执行、stdio MCP 或本地扫描。不兼容 Pi 的 TUI/CLI/TypeScript 插件 API；业务接口幂等由下游保证。

## 安装与运行

开发环境 Go 1.23.7+；SQLite 参考驱动需要 CGO。推荐先克隆仓库运行 `go run ./examples/basic`，无需 API Key。当前候选版已打公开 tag。在你的 Go 模块中执行：

```sh
go get github.com/qdxiao/pi-go@v1.0.0-rc.1
# 如需调用兼容 Chat Completions 的模型，再安装可选适配器
go get github.com/qdxiao/pi-go/adapters/chatcompletions@v1.0.0-rc.1
```

想看审批与恢复？在仓库根目录运行下面的测试。等待审批时工具不执行，保存决定也不触发工具，显式恢复后才执行一次。测试不需要模型 API Key。

```sh
go -C tests/tutorial test -run '^TestApprovalRequiresHostDecisionAndExplicitResume$' -v
```

其他验证命令：

```sh
# 在仓库根目录，全部独立模块都跑 race/test/vet/install
# PI_GO_GO 可指定 Go 二进制；未指定时使用 PATH 中的 go。
go run ./tests/check

# 最小示例
go run ./examples/basic

# 创建本地模块包并在干净项目真实 go get 验证，不远程发布
go run ./tests/releasecheck
```

默认不访问真实模型/MCP/云 bucket。外部数据库及 live 测试需要显式配置；SQL 测试必须使用可丢弃专用数据库。

## 文档

| 内容 | 入口 |
| --- | --- |
| 可替换 Loop 与自定义步骤 | [docs/自定义Loop.md](docs/自定义Loop.md) |
| SDK 详细教程与自定义编排 | [使用方法.md](使用方法.md) |
| 可运行教程工程 | [tests/tutorial/README.md](tests/tutorial/README.md) |
| 技术架构 | [技术方案.md](技术方案.md) |
| 实施与验收范围 | [完整实现计划.md](完整实现计划.md)、[功能矩阵](docs/v1功能矩阵.md) |
| 状态/Session/恢复 | [核心契约](docs/核心契约与状态机.md)、[会话与恢复](docs/会话与持久恢复.md) |
| 上下文/记忆 | [上下文与记忆](docs/上下文与记忆.md) |
| 工具/MCP | [工具调度](docs/工具调度与MCP.md)、[MCP](adapters/mcphttp/README.md) |
| 资源/附件 | [资源与附件](docs/资源与附件.md)、[S3/OSS](adapters/cloudstore/README.md) |
| 企业扩展 | [审批/预算/事件](docs/企业接入与事件.md)、[OTel](adapters/otel/README.md) |
| 模型与 SQL | [Chat Completions](adapters/chatcompletions/README.md)、[GORM](adapters/gormstore/README.md) |
| 迁移/本地发布 | [迁移指南](docs/迁移与发布.md)、[变更记录](CHANGELOG.md) |

群聊监测只是 [tests/activitymonitor](tests/activitymonitor) 的业务验证场景，不进入 SDK 领域层。整个验证目录说明见 [tests/README.md](tests/README.md)。

DeepSeek 已在聊天测试台完成真实联调；其他模型、MCP 和 S3/OSS 的真实服务验证仍需单独配置，当前不声明生产服务认证。参考 SQL 存储和长 Session 的成本及本机测量见 [性能实测](tests/性能实测.json)。

新增可交互验证应用：[聊天测试台](tests/chatagent/README.md)，支持 DeepSeek、网页搜索/读取、货币换算与实时执行链路。在该目录 `go run .` 后访问 http://127.0.0.1:8088。
