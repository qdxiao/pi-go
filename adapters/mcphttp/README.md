# 远端 MCP（独立可选模块）

只支持 Streamable HTTP，协商 2025-11-25 / 2025-06-18 / 2025-03-26。不启动 stdio、子进程或本地文件工具，不提供旧版 HTTP+SSE 双端点兼容。服务器与认证由宿主注册，模型只能看到工具名。

```go
c, err := mcphttp.New(mcphttp.Options{
    Endpoint: "https://tools.example.com/mcp",
    Prefix: "erp_", ServerVersion: "erp-2026-11-01",
    Headers: func(ctx context.Context, scope pi.Scope) (http.Header, error) {
        token, err := credentialsFor(scope) // 宿主实现；凭据不进入快照
        return http.Header{"Authorization": []string{"Bearer " + token}}, err
    },
    ResumeAttempts: 2,
})
tools, err := c.Tools(ctx, scope)
// cfg.Executor = c; req.Tools = tools; cfg.Policy 仍由宿主提供。
// 请求结束后按宿主连接生命周期调用 c.Close(ctx, scope)。
```

每个完整 Scope 单独初始化和保存 MCP 会话；同一 Scope 的请求保守串行，不同 Scope 可以并发。初始化只声明空客户端能力，不提供 roots/sampling/elicitation/tasks。支持工具分页、JSON/SSE 响应、服务端 ping、通知回调、上下文取消通知、DELETE 清理。需要 tasks 的工具不列出。所有返回内容作为惰性 JSON 文本保留，图片、资源 URL 等不自动下载。

每次调用前重新发现工具，对照 Run 固定的 Schema 和宿主 deployment version；不匹配产生已知错误，不执行远端动作。deployment version 是宿主兼容性承诺，不证明服务器业务实现没有变化。`_meta` 传递 RunID、稳定 CallID、Fence，服务端自行决定如何关联和保证业务幂等。

SSE 断流后仅在有事件游标且显式设置 ResumeAttempts 时 GET + Last-Event-ID 恢复；尊重 retry 和总超时/字节限制，绝不自动重发 tools/call POST。404 使会话失效，下一次发现/调用会初始化；当前调用返回未知结果错误，交由 Runtime 恢复策略处理。断线不能被当成业务取消成功。HTTP 重定向禁止，避免把 Scope 凭据送往其他地址。

本地协议测试位于 `tests/adapters/mcphttp`。`MCP_LIVE=1 MCP_ENDPOINT=... MCP_TOKEN=... go test -run TestLiveRemoteMCP` 仅验证真实服务发现与清理，不自动调用业务工具。真实服务尚未配置。

协议依据：[Transport](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports)、[Lifecycle](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle)、[Tools](https://modelcontextprotocol.io/specification/2025-11-25/server/tools)。
