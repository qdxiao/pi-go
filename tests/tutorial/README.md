# pi-go SDK 教程配套工程

这是 [SDK 详细使用教程](../../使用方法.md) 的可运行示例，不是 SDK 的业务功能。所有调用均从公开接口接入，不修改 Runtime。

## 运行

从 pi-go 根目录执行：

```sh
go -C tests/tutorial run .
go -C tests/tutorial run . -store sqlite -db /tmp/pi-go-tutorial.db
```

默认使用确定性 demo 模型，固定调用 `lookup_order` 查询 SO-1001，不需要密钥、不会访问外部模型，不理解任意自然语言输入。预期输出包括：

```text
[工具开始] lookup_order
[工具返回] lookup_order error=false
订单 SO-1001 的状态为 paid，金额 199.00 CNY。
[运行状态] completed
[Run] run-...
[Session] session-...
```

SQLite 保存 Run、Session、上下文与工具记录；每次启动生成新的任务和会话，不是复用上次 Session 续聊。数据库路径父目录需要已存在。`memory` 模式在进程退出后丢失数据。

如使用本机 Go 包装器遇到工具链下载问题，可指定已安装的 Go，例如设置 `GOTOOLCHAIN=local`，再运行你机器上的实际 Go 可执行文件。SQLite 驱动需要 CGO。

## 换成 DeepSeek

先通过自己的安全配置方式设置 `DEEPSEEK_API_KEY` 和 `DEEPSEEK_MODEL`（账户支持的模型 ID），然后执行：

```sh
go -C tests/tutorial run . -provider deepseek -store sqlite -db /tmp/pi-go-tutorial.db -input '查询订单 SO-1001，解释一下状态'
```

真实模式会调用你的模型账户；密钥只读环境变量，不写入源码、Metadata 或数据库。工具查询的仍是演示 Repository，没有真实订单修改操作。测试代码不运行真实 DeepSeek。

## 从哪里开始修改

| 代码 | 替换成什么 |
| --- | --- |
| `OrderRepository` / `demoOrders.Find` | 自己的领域服务、SQL 查询或 RPC client；用认证 Scope 过滤对象 |
| `buildTools` | 自己的工具名称、参数 schema、版本、超时与业务错误映射 |
| `referenceBuilder.Build` | 自己的参考规则或 RAG 上下文；来源用稳定版本记录 |
| `execute` 的模型分支 | 自研 Model / 模型网关 / 已配置的供应商实例 |
| `execute` 的存储分支 | StateStore/SessionStore 自定义实现，或自己的 GORM 连接 |
| `scope` | 由宿主认证结果生成；固定身份只用于这个 CLI 示例 |
| `pi.Config` | Policy、预算组件、记忆、资源、观测等依赖 |
| `pi.Request` | 当前输入、工具范围、Agent 版本、预算、会话与追踪关联 |

业务方法通过注入接口进入 Executor；这不是开放 Shell 或任意本地文件工具。参考 ContextBuilder 展示正式的上下文转换点，Hooks 只观察或否决，不改内部历史。

## 自定义一个 Run 内的 Loop

```sh
go -C tests/tutorial run . -loop reviewed
```

[custom_loop.go](custom_loop.go) 展示前置业务检查 → 模型 → 工具 → 模型 → 审查 → 明确完成，终端列出已持久化步骤。模型返回文本后仍能进入业务步骤；默认 `-loop default` 保持原行为。详见 [自定义 Loop 教程](../../docs/自定义Loop.md)。

## 两个 Agent 如何编排

[workflow.go](workflow.go) 提供宿主函数 `RunOrderWorkflow`：提取 Agent 只产出订单号，宿主严格解析并用业务 Repository 验证，解释 Agent 只接收已确认事实。两个阶段用 ParentRunID 和 workflow_id 关联。

它是一次顺序执行的示例，不是持久工作流引擎；生产宿主仍需保存阶段并恢复已有阶段 Run。验证非法身份字段、额外 JSON、订单不存在时不会启动解释阶段：

```sh
go -C tests/tutorial test -run TestHostWorkflow -v
```

## 验证

```sh
go -C tests/tutorial test -race ./... -count=1
go -C tests/tutorial vet ./...
```

覆盖：

- 内存与真实 SQLite 的完整“模型 → 参数验证 → 工具 → 模型”循环。
- 不同租户访问业务订单时不能泄露数据。
- ContextBuilder 的修改进入持久上下文，而 BeforeModel 修改副本不会改真实请求。
- 等待审批期间工具不执行；DecideApproval 只保存决定；显式 Resume 才执行一次工具。
- 两 Agent 串联时宿主执行严格结构/业务校验，非法候选不能进入下一阶段。

`go.mod` 采用相对本地 replace；复制到其他项目时需要改成你的实际路径。依赖模块的 replace 不会传递到最终宿主。
