# S3 / OSS 云端资源与附件

独立可选模块，核心不引入云 SDK。S3 使用 AWS Go SDK v2 `service/s3 v1.78.0`，OSS 使用 Alibaba Cloud OSS Go SDK v2 `v1.1.0`，兼容 Go 1.23。宿主构建 SDK Client、注入按 Scope 的客户端与 Locator；可使用 IAM/STS/工作负载身份，不在 pi-go 快照中保存凭据。

```go
store, err := cloudstore.New(cloudstore.Options{
    Scheme: "s3", // OSS 则填 oss 并使用 OSSBackend
    Backend: cloudstore.S3Backend{Clients: func(ctx context.Context, s pi.Scope) (cloudstore.S3API, error) {
        return clientsForScope(ctx, s) // 宿主建立、认证和授权 SDK Client
    }},
    Locate: func(ctx context.Context, s pi.Scope) (cloudstore.Location, error) {
        return cloudstore.Location{Bucket: "company-agent", Prefix: "pi-go"}, nil
    },
})
a, err := store.PutStream(ctx, scope, reader, pi.ArtifactOptions{
    ContentType: "application/pdf", Size: -1, MaxBytes: 64 << 20,
})
opened, err := store.Open(ctx, scope, a)
// 处理 opened.Body；始终 Close。完整读到 EOF 才完成 SHA256 校验。
// cfg.Resources = store 可读取同一作用域内的指令/Skill/模板。
```

对象键为 `<prefix>/<完整Scope哈希>/<随机对象ID>`，读取/删除先验证 scheme、bucket、Scope 前缀及规范化路径，越权请求不会到达 SDK。手工上传的 AGENTS.md 也必须位于该作用域前缀。跨用户共享指令等不同权限模型可由宿主实现 ResourceResolver。

上传使用流式单对象 Put（默认上限 256MiB，可配置至 5GiB），不落本地文件；不提供 multipart 上传平台。S3 用 If-None-Match、OSS 用 ForbidOverwrite 禁止覆盖随机对象名。上传不自动重试非可回放 Body。原生版本 ID 优先；没有版本控制时使用 SHA256 作为版本，下载时验证内容，建议在生产启用 bucket versioning。native version 与内容 Hash 分工不同，ETag 不被当成 SHA256。

Size=-1 表示未知长度；声明长度、读取上限和实际流长度都会检查。上传超时/失败可能留下未引用对象，宿主应配置 bucket 生命周期清理。ExpiresAt 保存为对象元数据，读取时拒绝过期对象；实际物理删除、合规保留、加密、region、网络超时及 IAM 权限均通过宿主 SDK/云配置管理。旧版整块 []byte 接口保留，处理大对象应使用 Open/PutStream。

`tests/adapters/cloudstore` 用真实 AWS/OSS SDK 请求本地 TLS 服务，验证版本请求、原生签名、字节流、租户隔离、哈希、路径与删除；这不等于真实云服务验收。

真实服务测试显式设置 `CLOUD_LIVE=1`，并配置 `PI_GO_S3_BUCKET/REGION` + AWS_ACCESS_KEY_ID/AWS_SECRET_ACCESS_KEY（可选 AWS_SESSION_TOKEN），或 `PI_GO_OSS_BUCKET/REGION` + OSS_ACCESS_KEY_ID/OSS_ACCESS_KEY_SECRET（可选 OSS_SESSION_TOKEN）。`PI_GO_<S3|OSS>_ENDPOINT` 可覆盖测试端点。仅使用专用测试 bucket；测试上传随机作用域对象并删除，不创建 bucket。没有凭据时跳过。

依据：[AWS S3 Go v2](https://docs.aws.amazon.com/sdk-for-go/v2/developer-guide/go_s3_code_examples.html)、[OSS Go v2](https://www.alibabacloud.com/help/en/oss/developer-reference/manual-for-go-sdk-v2/)。
