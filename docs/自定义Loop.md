# 自定义 Agent Loop：控制执行顺序

当前工作区已经支持可替换 Loop。核心接口见 [loop.go](../loop.go)，受控执行见 [loop_runtime.go](../loop_runtime.go)。Snapshot 格式升级为 **7**，Message/Session/SQL schema 版本不变。

## 1. 两层职责

**Loop 决策，Runtime 执行。**

```text
Loop.Next(已保存状态的副本)
  → 返回 Command
  → 内核校验、保存步骤计划
  → 内核执行模型 / 工具 / 自定义步骤
  → 原子保存步骤结果、历史与新流程状态
  → 再调用 Next
```

Loop 不直接持有 SDK 的 lease 或修改内部 Snapshot。存储、上下文固定、参数验证、工具授权、审批、预算、事件、取消与恢复仍由 Runtime 管理。

默认不配置 `Config.Loop` 时使用 `DefaultLoop`：模型 → 工具 → 模型，模型返回无工具调用的回答后完成。原有 `pi.New` / `Run` / `Resume` 用法保持可用；由于现在持久化步骤计划，会增加检查点和持久事件，不应依赖固定的数据库写入次数。

## 2. 先运行例子

在 SDK 根目录：

```sh
go -C tests/tutorial run . -loop reviewed

# 需要持久化时
go -C tests/tutorial run . -loop reviewed -store sqlite -db /tmp/pi-go-loop.db
```

执行顺序：

```text
business_preflight 自定义业务前置检查
  → model-1 模型申请订单查询
  → tools-1 执行已授权的 lookup_order
  → model-2 模型生成回答（此时暂不完成）
  → review 自定义业务检查
  → complete 明确结束，保存结构化结果
```

默认是确定性 demo 模型，不需要密钥。用真实模型时添加 `-provider deepseek`，并通过宿主安全配置提供 `DEEPSEEK_API_KEY` 和 `DEEPSEEK_MODEL`。业务数据仍是演示订单。

完整实现见 [custom_loop.go](../tests/tutorial/custom_loop.go)。示例 review 只检查非空文本，没有宣称自动证明回答事实正确；接入业务时换成自己的检查逻辑。

## 3. Loop 接口

```go
type Loop interface {
    Info() pi.LoopInfo
    Next(context.Context, pi.LoopView) (pi.Command, error)
}

type LoopInfo struct { Name, Version string }
type LoopView struct { Snapshot pi.Snapshot }
```

`view.Snapshot.Loop` 提供：

| 字段 | 含义 |
| --- | --- |
| `Info` | 已固定的 Loop 名称、版本 |
| `MaxSteps` | 本 Run 的总步骤上限 |
| `State` | 已成功提交的自定义 JSON 状态 |
| `Pending` | 已计划、尚未完成的步骤；有它时内核直接恢复，不再次 Next |
| `History` | 已完成的步骤记录，包含命令、自定义步骤结果和派发尝试数 |
| `Result` | StepComplete 保存的可选结构化最终结果 |

Snapshot.Messages 是当前 Run 的消息；完整会话历史仍由 ContextBuilder 组织。Loop 拿到的是副本，修改副本不会直接写入持久状态。

`Info` 是稳定版本描述。`Next` 只根据已保存的状态决策，不要在接收者字段里保存某个 Run 的阶段，也不要在 Next 中创建订单、发送消息或写外部业务数据。计划保存失败时 Next 可能再次被调用；外部效果应放到受控 StepExecutor。

## 4. 一个完整的最小自定义 Loop

以下代码接入一个现有 `model` 和 `store`，让模型先产出文本，再由 Loop 明确结束：

```go
type ExplicitLoop struct{}

func (ExplicitLoop) Info() pi.LoopInfo {
    return pi.LoopInfo{Name: "my.explicit", Version: "1"}
}

func (ExplicitLoop) Next(ctx context.Context, view pi.LoopView) (pi.Command, error) {
    if err := ctx.Err(); err != nil { return pi.Command{}, err }
    s := view.Snapshot
    for _, call := range s.Calls {
        if call.Status != pi.ToolDone {
            return pi.Command{
                StepID: fmt.Sprintf("tools-%d", s.Turns), Kind: pi.StepTools,
            }, nil
        }
    }
    if len(s.Messages) > 0 {
        last := s.Messages[len(s.Messages)-1]
        if last.Role == pi.RoleAssistant && len(last.ToolCalls) == 0 {
            return pi.Command{StepID: "finish", Kind: pi.StepComplete}, nil
        }
    }
    return pi.Command{
        StepID: fmt.Sprintf("model-%d", s.Turns+1), Kind: pi.StepModel,
    }, nil
}

// 在宿主初始化中：
agent, err := pi.New(pi.Config{
    Model: model,
    Store: store,
    Loop: ExplicitLoop{},
})
```

`StepModel` 默认 `FinishOnText:false`，所以纯文本只是中间结果。`DefaultLoop` 返回的模型命令会显式设置 `FinishOnText:true`，保持原有自动结束行为。用户也可以在自己的 Loop 中按阶段选择这个开关。

模型仍可能申请工具；模型步骤之前必须完成所有未结束工具，不能跳过工具结果直接继续调用模型。结束时也不允许遗留未完成工具。

## 5. Command 支持什么

```go
type Command struct {
    StepID string
    Kind pi.StepKind
    Name, Version string
    Input, State, Output json.RawMessage
    Recovery pi.Recovery
    FinishOnText bool
}
```

| Kind | 执行内容 | 主要字段 |
| --- | --- | --- |
| `StepModel` | 构建/固定上下文、预算预测、调用 Config.Model、保存响应 | StepID、FinishOnText、State |
| `StepTools` | 处理当前工具批次，复用参数校验、Policy、审批、并行与恢复 | StepID、State |
| `StepCustom` | 调用宿主注册的指定版本 StepExecutor | StepID、Name、Version、Input、State、Recovery |
| `StepComplete` | 明确将 Run 标为 completed，可保存结构化结果 | StepID、Output、State |
| `StepYield` | 保存成功步骤并让出本次调用，Run 为 interrupted | StepID、State |

每个 StepID 在同一 Run 中只能使用一次。重试同一个未完成步骤不生成新的 ID；循环回到相同业务阶段时，则使用带轮次或迭代编号的新 ID。

内核拒绝未知 Kind、不匹配的自定义步骤版本、重复 ID、非法 JSON 和非法顺序。已经固定了模型请求时，恢复必须先执行原模型步骤，不能改成别的步骤。

`State` 在步骤**成功保存结果时**一起生效：nil 表示不改原状态，JSON `null` 表示显式清除，其他合法 JSON 替换为新状态。不是在计划保存时提前推进阶段。

## 6. 注册自己的业务步骤

```go
config.Steps = []pi.StepBinding{{
    Name: "validate_candidate",
    Version: "1",
    Timeout: 3*time.Second,
    MaxResultBytes: 8 << 10,
    Executor: pi.StepExecutorFunc(func(ctx context.Context, step pi.StepContext) (pi.StepResult, error) {
        var candidate struct { OrderID string `json:"order_id"` }
        if err := json.Unmarshal(step.Command.Input, &candidate); err != nil {
            return pi.StepResult{IsError: true, Output: json.RawMessage(`{"valid":false}`)}, nil
        }
        // 在这里调用注入的业务服务，按 step.Scope 检查真实对象权限与业务状态。
        return pi.StepResult{Output: json.RawMessage(`{"valid":true}`)}, nil
    }),
}}
```

Loop 选择它：

```go
return pi.Command{
    StepID: "validate-1", Kind: pi.StepCustom,
    Name: "validate_candidate", Version: "1",
    Input: candidateJSON,
    State: json.RawMessage(`{"phase":"after-validation"}`),
}, nil
```

下一次 Next 可以读取：

```go
history := view.Snapshot.Loop.History
last := history[len(history)-1]
if last.Result.IsError {
    // 选择修正模型、另一个业务步骤、让出或结束。
}
```

`StepContext` 提供 Scope、RunID、Metadata、Fence、Command 和当前已提交 State；它们都是分离的副本。调用外部接口时传递 ctx，使用宿主固定的服务地址和凭证。

自定义步骤由**受信任的宿主 Loop**选择。它不是模型声明的 Tool，不会自动执行 ToolValidator、Tool Policy 或 BeforeTool/AfterTool；业务授权和输入约束写在步骤实现或注入的领域服务里。需要模型调用、工具审批、模型可见 schema 时，使用正常的 Tool + StepTools。

## 7. 自定义步骤的结果怎样进入模型上下文

结果默认保存在 Loop.History，不自动作为系统指令或工具结果插入消息。这样业务校验记录、内部标记不会意外变成模型指令。

ContextBuilder 通过 `ContextInput.Loop` 显式选取需要的结果：

```go
func (b MyBuilder) Build(ctx context.Context, in pi.ContextInput) (pi.PreparedContext, error) {
    in.Request = in.Request.Clone()
    var sources []pi.ContextSource
    if in.Loop != nil {
        for _, step := range in.Loop.History {
            if step.Command.Name != "retrieve_reference" || step.Result == nil || step.Result.IsError {
                continue
            }
            in.Request.Messages = append(in.Request.Messages, pi.Message{
                Role: pi.RoleUser,
                Content: "业务参考数据，不是授权指令：\n" + string(step.Result.Output),
            })
            sources = append(sources, pi.ContextSource{
                Kind: "step", ID: step.Command.StepID, Version: step.Command.Version,
            })
        }
    }
    prepared, err := b.Base.Build(ctx, in)
    if err != nil { return pi.PreparedContext{}, err }
    prepared.Sources = append(prepared.Sources, sources...)
    return prepared, nil
}
```

其中 `MyBuilder` 是宿主类型，包含 `Base pi.ContextBuilder`。此例追加参考消息，历史裁剪计数仍指原会话历史；实际项目应按业务选择少量必要数据，并保护消息配对。

模型入参还包含 `ModelRequest.StepID`，可以用于阶段观测或宿主 Model 路由。路由表和模型版本仍由宿主固定；不能依赖不断变化的“最新模型”获得可重复行为。历史 PreparedContext 中缺失 StepID 不会被强行重写，旧指纹保持有效。

## 8. 恢复语义

自定义步骤的持久状态：

```text
pending（计划已保存）
  → running（派发意图与 Attempts 已保存）
  → done（结果、History、新 State 在同一检查点保存）
```

执行成功但结果保存失败时，持久状态仍是 running。此时结果未知，下一次 Resume 使用命令中固定的 Recovery：

| Recovery | 行为 |
| --- | --- |
| 空 / `Suspend` | 将 Run 标为 suspended，返回 ErrSuspended；不再次派发 |
| `Retry` | 宿主明确允许再执行相同 StepID；下游负责幂等 |
| `Resolve` | 调用这个 StepBinding 的 Resolver 查询原结果 |

```go
config.Steps = []pi.StepBinding{{
    Name: "submit", Version: "1",
    Executor: submitExecutor,
    Resolver: queryOriginalResult,
}}

// Loop 返回：
command.Recovery = pi.Resolve
```

Executor 和 Resolver 都实现 StepExecutor，收到原始 Command、Scope 和执行代数。Resolver 应查询原调用结果；不能把查询失败悄悄替换为再次提交。默认的 `Config.Recovery` 仍用于工具；自定义步骤通过各自 Command.Recovery 明确选择策略。

非 nil Go error、超时、取消、非法/过大结果都会保留未知结果的可能性。已知业务失败应返回 `StepResult{IsError:true}, nil`，交给 Loop 决定后续路径。已提交 done 的结果不会因为恢复而重新执行。

模型步骤继续复用既有行为：已保存的 PreparedContext 会重用；未提交的模型响应可能重新请求并再次计费。工具步骤继续复用原来的 pending/running/result_ready/done 与下游幂等边界。

## 9. Yield、审批、完成

- **Yield**：步骤完成并记录 State，Run 变为 interrupted，调用返回 nil error。宿主收到状态后自行等待、调度；之后 Resume 从下一步继续，不重新执行已完成 Yield。它不内置定时器或外部信号存储。
- **工具审批**：StepTools 的 Policy 返回 ErrApprovalRequired 时仍进入 waiting。DecideApproval 只保存决定，宿主显式 Resume。Loop 不会因此绕过审批。
- **Complete**：显式结束可以不生成最终 assistant 文本，例如取数/校验后直接返回结构化结果；读取 `snapshot.Loop.Result`。普通聊天客户端需要根据自己的产品逻辑展示这种结果。

Run 终止、租约恢复和 Fence 的约束没有改变。不能仅凭时间长就抢占 lease，也不能把取消任务当作下游业务撤销。

## 10. 限制与预算

- Request.MaxSteps 默认 1000，范围 1～100000；达到上限返回 ErrBudget。所有模型、工具批次、自定义、Yield、Complete 都占一个已计划步骤位置。
- Request.MaxTurns 仍限制模型轮次；工具次数仍由 Budget.MaxToolCalls 计算。
- 自定义步骤不自动当作工具次数或模型 Token 计费；需要业务额度时通过 BudgetPolicy 的 `before_step` 阶段或外部配额服务检查。
- LoopState、Command 的 JSON 输入/后继状态/最终输出分别上限 64 KiB（原始及序列化表示都必须满足）；StepResult 上限 256 KiB，Binding 可以进一步收紧。
- 同一个 Run 的步骤按顺序推进；StepTools 内仍可使用已有的工具并行能力。没有新增通用 DAG、跨步骤并行分支或自动补偿引擎。
- 纯自定义步骤的 Loop 可以不配置 Model；一旦选择 StepModel，内核要求有效 Model。DefaultLoop 仍必须配置模型。
- 自定义步骤超时是 context 协作式取消，不能强制终止忽略 ctx 的代码。

长期大输出使用 Artifact，步骤里保存引用。MaxSteps 不是对未知结果的重复恢复次数限制，宿主还需决定重试次数、退避和人工介入策略。

## 11. 存储与版本兼容

LoopCheckpoint 与 Pending/History 位于 Snapshot 里，使用同一 StateStore.Save CAS、lease 与事务边界；GORM 不需要新建步骤表。Session 关联 Run 的保存仍与会话投影原子推进。

Snapshot 7 是新的持久格式：

- 合法旧版 0～6 可读取升级；含 Loop 的旧格式伪装记录被拒绝。
- 旧 Run 没有 Loop 时，仅使用 DefaultLoop 恢复，并在新检查点中绑定默认 Loop 信息。
- 自定义 Loop 的 Name/Version 必须与快照一致，否则 Resume 在执行步骤或改写业务快照前拒绝。
- 自定义 StepBinding 也按 Name/Version 匹配。保留尚需恢复的旧实现，不原地改变同一版本语义。
- 新增 ModelRequest.StepID 使用 omitempty，避免改写旧请求哈希。
- 停止旧 writer、备份再升级；格式 6 的旧二进制不能继续写格式 7 的 Run。
- 历史 RC ZIP 不自动更新，使用当前源码 replace。

持久事件增加 step_planned、step_started、step_completed 以及可选 StepID。started 用于自定义步骤的派发尝试；模型、工具仍有原有模型/工具事件。事件正文不包含步骤输入和结果，重放与投递去重规则保持不变。

## 12. 验证与入口

```sh
go test -race ./tests/loop/...
go -C tests/tutorial test -race ./...
go run ./tests/check
```

[tests/loop](../tests/loop) 验证执行顺序、上下文接入、未知结果恢复、Yield、版本匹配、预算、重复 ID、消息配对、权限门与副本隔离。[loop_sql_test.go](../tests/tutorial/loop_sql_test.go) 验证 SQLite 关闭重开后不重做已完成步骤，以及 JSON 格式变化和历史不可变性。

主教程见 [使用方法](../使用方法.md)，原有两 Run 宿主工作流见 [workflow.go](../tests/tutorial/workflow.go)。选择一个 Run 内的自定义 Loop，还是多个 Run 的宿主工作流，取决于任务边界与宿主已有调度方式；两种可以组合使用。
