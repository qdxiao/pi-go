# 可选 OpenTelemetry 适配器

依赖 OTel API v1.34.0，核心和 observability 包仍只有标准库。宿主配置 MeterProvider/TracerProvider、采样、OTLP exporter、collector 和资源属性；本模块不安装全局 provider 或启动服务。

```go
recorder, err := oteladapter.New(meterProvider.Meter("my-agent"), tracerProvider.Tracer("my-agent"))
observer := &observability.Observer{Recorder:recorder, Tracer:recorder, Logger:logger}
cfg.Model = observer.Model(model)
cfg.Executor = observer.Executor(executor)
cfg.DurableEvents = observer
```

输出 pi_go.operations 计数、pi_go.operation.duration 秒直方图，以及 pi-go.model/pi-go.tool Span。指标仅按 operation/error.kind 标记，避免租户/Run 高基数标签。Span 的 Run/Call/Tenant 字段可通过 Observer.Redact 删除/哈希。错误状态不导出原始错误正文，消息、参数、结果、凭据从不进入此适配器。

`tests/adapters/otel` 使用 OTel SDK 的本地 in-memory span exporter 和 manual metric reader 验证；不声称已连接你的监控平台。
