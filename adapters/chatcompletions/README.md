# Chat Completions 模型适配器

可选、独立 Go 模块，仅标准库和 pi-go 核心依赖。提供 DeepSeek 和 Mistral 的配置入口，以及受显式能力约束的兼容协议入口。当前 module 路径为用户确认保留的占位，不代表已远程发布。

```go
model, err := chatcompletions.NewDeepSeek(chatcompletions.Options{
    APIKey: os.Getenv("DEEPSEEK_API_KEY"),
    Model: os.Getenv("DEEPSEEK_MODEL"),
    Streaming: true,
    MaxOutputTokens: 4096,
})
runtime, err := pi.New(pi.Config{Model:model, Store:store, Executor:tools})
```

检查每个 err。模型名显式提供，不硬编码某个随时可能变化的模型别名。NewDeepSeek 默认基础地址 https://api.deepseek.com，添加 thinking disabled 默认值；可通过 Extra 配置供应商参数。NewMistral 默认 https://api.mistral.ai/v1，不发送 DeepSeek 参数。

## 能力、媒体与凭据

Model.Info 返回供应商、模型、宿主配置的 Revision 和能力。Tools/Streaming/Usage 按供应商入口声明；具体模型可用性仍需账户验证。Images/Files 必须显式启用，不能把整个供应商所有模型都视为多模态。

图片/附件需要注入 MediaResolver，接收 Scope 和版本化 Artifact，返回 image URL、data URL 或供应商 FileID/FileData。核心不读取本地文件，也不会自动下载 URI。原始 Prepared 保存逻辑附件引用，临时签名/媒体解析由适配器执行；解析器须兑现指定版本与权限。

Mistral 文件块与这里的 file_id/file_data 映射不同，NewMistral 明确拒绝 Files；图片等共同协议能力可用。未支持的媒体显式报 ErrUnsupported，不静默删除。不存在“启用布尔值就适用于所有供应商”的保证。

APIKey 可作为适配器实例配置，也可通过 Credentials(ctx, Scope) 从宿主凭据服务取得。它们不写入 SDK Request.Metadata、历史或 ModelInfo。基础 URL 来自宿主配置，不由模型参数决定。默认只接受 HTTPS；测试/内网 HTTP 需显式 AllowHTTP。

## 流式、工具和用量

普通 Model.Generate 保留文本回调；可选 DetailedModel.GenerateDetailed 发出 text/tool/reasoning/usage 类型分片。Runtime 映射为 text_delta 和 model_delta，分片都是临时展示信息。

工具参数按 index 拼接，最终 JSON、角色、调用 ID、结束原因校验成功后才返回完整 Message，Runtime 保存后才允许执行。SSE 必须有结束原因与 [DONE]；断流返回 ErrTruncated，保留 Prepared 供显式恢复，不能把半个参数执行出去。

返回消息使用 Message Version=2，记录 Model、FinishReason、Usage、供应商响应 ID，并保存 reasoning_content 以便支持相应供应商的工具续轮。Reasoning 为第三方模型返回的数据，不自动作为规则或工具授权；不需要时保持 thinking disabled，展示/审计仍由宿主策略管理。

Snapshot.KnownUsage 仅合计已提交的本 Run assistant 用量，并另返回没有用量的响应数量。未提供计数不视为免费；中途断网或提交失败的供应商费用还需外部对账，不能仅凭成功历史推算全部账单。

## 限制、错误和重试

- 默认单请求 90 秒超时、输出上限 4096、响应 8 MiB、请求 32 MiB；均可配置。自定义 HTTP Client 的 timeout 由宿主决定，默认拒绝重定向。
- MaxAttempts 默认 1，最多 8。显式开启后仅在 HTTP 429/502/503/504 且尚未进入成功响应流时重试；退避遵循 context 并封顶一分钟。
- 不自动重试模糊的网络发送错误或半截 SSE，这些可能已产生模型费用。
- APIError 保留状态和 Retry-After 等结构信息，Error 不附带响应正文或凭据。
- 只允许 Extra 设置非保留供应商参数，不能借其覆盖 messages/tools/model/stream 等核心字段。

## 验证与来源

测试集中于 tests/adapters/chatcompletions 独立模块，包含 SSE 工具分片、reasoning 续轮、Usage、媒体解析、限流重试、取消、截断和 Mistral 参数差异。实际 API 测试默认跳过：

```sh
DEEPSEEK_LIVE=1 go -C tests/adapters/chatcompletions test -run TestDeepSeekLive -v -count=1
MISTRAL_LIVE=1 go -C tests/adapters/chatcompletions test -run TestMistralLive -v -count=1
```

从 SDK 根目录执行，分别设置对应 KEY/MODEL 环境变量。DeepSeek 的 opt-in 测试复用业务案例，但协议实现与核心不含该业务。

协议实现参考 [DeepSeek Chat Completions](https://api-docs.deepseek.com/api/create-chat-completion/)、[thinking 模式](https://api-docs.deepseek.com/guides/thinking_mode/) 和 [Mistral Chat](https://docs.mistral.ai/api/endpoint/chat)。没有真实凭据时，模拟服务测试只能证明所测协议行为，不能冒称厂商真实联调通过。
