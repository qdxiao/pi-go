# pi-go 聊天测试台

一个实际使用 pi-go 的独立测试应用：Go 后端 + 内嵌 HTML/CSS/JavaScript 前端，无需 npm、构建前端或安装浏览器驱动。所有业务代码在 `tests/chatagent/`，不把服务入口加入 SDK 核心。

## 启动

需要 Go 1.23+ 和 CGO（SQLite）。在本目录执行：

```sh
go run .
```

打开 **http://127.0.0.1:8088**。右上角设置中选择 DeepSeek，填账户可用模型 ID 和 API Key 即可真实聊天。密钥只保存于本机服务端内存，不返回给浏览器、不写入源码/数据库/localStorage；重启后需重新配置，或用宿主环境变量注入。

```sh
# 可选环境变量（不要把实际 Key 提交到仓库）
export DEEPSEEK_MODEL=你的模型ID
# DEEPSEEK_API_KEY 从你的安全环境注入
# TAVILY_API_KEY 可选
# DEEPSEEK_BASE_URL 可选的宿主模型网关
# PI_CHAT_ADDR 默认 127.0.0.1:8088，仅允许回环地址
# PI_CHAT_DB 默认 .data/chat.db
go run .
```

没有模型配置时启动演示模式，明确标注“规则驱动，非模型回答”。演示模式也实际经过 pi-go Run/模型接口/Schema/工具/检查点，工具实际联网，不伪造工具数据；仅支持页面给出的规则示例，不是自由对话模型。

## 功能

- 会话列表、多轮聊天、SQLite 历史、刷新后恢复选中会话。
- 模型文本流式输出；桌面右侧执行链路，窄屏通过右上角 ◫ 打开，× 关闭。
- 任务排队、模型请求/返回、工具名称/参数/结果/耗时、检查点 revision、用量与完成状态。
- 参数和结果可折叠查看；这是实际可观察事件，不输出模型隐藏思维链。
- 停止生成（未完成的运行保留旧记录，下条消息新开会话）；SSE 断线按事件 ID 续传，断开网页不自动取消后台任务。
- 已结束回答可“查看执行过程”；内存事件不在时从 SQLite 已提交快照重建工具记录，不伪装为原始实时分片。

## 内置工具

| 工具 | 实现 |
| --- | --- |
| web_search | 配置 Tavily 时调用正式 Search API；否则用 Bing 公开 RSS，后者是尽力而为的公共接口，可能受地区/可用性限制，失败会明确返回 |
| read_webpage | 读取公开 HTTP/HTTPS 的 HTML、纯文本、JSON；不执行 JavaScript，不支持登录态、验证码、截图/点击或浏览器自动化 |
| convert_currency | Frankfurter v2，无需 Key；返回参考汇率日期/来源，big.Rat 十进制运算，按目标币种常见小数位输出，不含手续费 |

这里的“浏览器查询”是云端联网搜索与页面读取 function tools，不启动本地 Chrome、shell 或 stdio 子进程。完整交互式浏览器可由宿主再接远程 MCP。

网页读取限制 80/443，解析 DNS 后阻止回环/私网/链路本地地址，在连接时固定解析结果；重定向重新验证。不自动访问任意本地文件。仅导出纯文本，前端用安全 DOM 节点渲染，外部内容不会通过 innerHTML 执行。

汇率为按日参考数据，不是盘中实时报价或银行结算价；日期以工具真实返回为准。

## 建议测试

1. `100 美元换成人民币`：观察两轮模型与汇率工具。
2. `搜索 Go 编程语言 官方文档`：观察网页搜索和来源链接。
3. `读取 https://example.com`：观察公开网页提取。
4. `搜索 Go 官方文档，并把100美元换成人民币`：一次模型批次调用两种工具。
5. 真实模型下追问上一轮，观察 Session 上下文；测试停止、刷新及查看历史链路。

## 存储与边界

认证 Scope 由宿主的 HttpOnly 随机本机 Cookie 构造，不接受消息里的租户字段；不同浏览器 Cookie 不能读取对方会话。此应用只供本机验证，不是生产认证/多人管理系统，配置在同一本机服务实例间共享。浏览器配置接口限制同源 JSON，服务拒绝非回环 Host。

运行最多 10 轮模型、12 次工具派发、3 分钟；同时最多 4 个任务，进程内保留最近约 100 个运行的事件，正文进入 SQLite，不把密钥放进 Metadata。不可恢复错误/超时仍保留检查点；进程崩溃遗留执行权须按 SDK 的确认停旧 worker / InspectLease / RevokeLease 流程处理，不自动偷取租约。

## 验证

```sh
go test -race ./... -count=1
go vet ./...
node --check web/app.js
```

覆盖正式 DeepSeek 适配器的模拟 SSE 多轮、工具回传、真实 pi-go 生命周期、顺序事件/游标、持久历史重建、跨 Cookie 隔离、金额精度、SSRF 拒绝、配置密钥不泄露与同源校验。

已使用用户授权的 DeepSeek Key + deepseek-flash 完成真实搜索/换汇联调，密钥不保存于本目录；验证记录见 `验证记录.md`。根目录 `go run ./tests/check` 自动发现本独立模块，当前共 16 个模块。

协议参考：[Tavily](https://docs.tavily.com/documentation/api-reference/endpoint/search)、[Frankfurter](https://frankfurter.dev/)。
