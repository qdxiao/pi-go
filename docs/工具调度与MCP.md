# 工具调度、版本与恢复

## 声明与注册

`Request.Tools` 随 Run 固定，不能在恢复中替换。Tool.Version 由宿主设定；需要强制绑定执行器时使用不可变 `NewToolRegistry([]ToolBinding)`，注册要求非空版本；恢复时必须提供同版本执行器。Registry 拒绝版本/Schema 不匹配，返回已知 IsError。普通 ToolExecutor 接口保留，宿主可以直接注入 function callback、HTTP、RPC 或自己的协议适配器。

Tool.Timeout 是协作式 context 超时；不能终止忽略 context 的 Go callback 或撤回已经发出的远端操作。Tool.MaxResultBytes 默认 1MiB，超限后保留“结果过大”的已知错误文本，原结果应由宿主存附件再返回引用。Tool.Recovery 可覆盖 Runtime 默认策略，RecoveryDecider 则对未知调用给出最终决策。业务幂等仍由下游实现。

ToolValidator 只把匹配 ErrInvalidInput 的错误视作参数拒绝；Schema/依赖故障中止运行。校验通过后仍要执行 Policy 和 BeforeTool。禁止或等待策略不等于模型可自行批准。

## 顺序、并行与检查点

MaxParallelTools 默认为 1；设置大于 1 后，同一批次工具在限额内并行。任何工具声明 ExecutionModeSequential 时整批顺序执行。全批预检按原顺序执行，通过后才派发新调用。BeforeTool/Policy 串行，Executor 和 AfterTool 在并行模式下可能同时调用，宿主实现必须线程安全。

工具状态为 pending → running → result_ready → done；顺序执行可直接 running → done。参数拒绝可以 pending → result_ready/done，Rejected=true 且结果必须是已知错误。result_ready 表示结果已保存，但前面的调用尚未发布。该结果不可修改，恢复时不会重新执行。模型历史严格按原始调用顺序追加，ToolEnd 事件则按实际完成/提交顺序发出。已有已知结果不必等整批成功才保存。

出现执行错误后停止派发新的调用，等待已经开始的调用保存结果；若执行权或存储失败则取消工作 context，仍不能假设远端已撤回。结果未能持久化的 running 调用按未知处理。最大并发并不代表分布式限流，跨 Runtime 配额属于宿主策略。

P6 引入 Snapshot 4（当前为 7），消息版本仍为 2。0–3 的合法快照可通过 UpgradeSnapshot 读取，旧版本中出现 result_ready/Rejected 等新字段会被拒绝。工具新字段使用 omitempty，避免改变旧版本已固定模型请求的指纹。旧执行器不得读取更高版本快照继续执行。

## 远端 MCP

见 [MCP 模块说明](../adapters/mcphttp/README.md)。服务地址、凭据、Scope 映射、版本由宿主注册，不从模型参数读取；无 stdio 或本地工具实现。MCP 服务声明和资源内容都是数据，不是权限来源。
