# JSON Schema 参数校验（独立可选模块）

使用 `github.com/santhosh-tekuri/jsonschema/v5 v5.3.1`，默认 Draft 2020-12。配置 `cfg.Validator = jsonschema.New(nil)`；宿主可换成自己的 ToolValidator。

Run 建立前编译声明；Schema/加载错误会中止运行。调用参数不符合 Schema 时，返回已知 IsError 工具结果给模型，不调用外部执行器。核心同时拒绝重复 JSON 键；数字使用 json.Number，避免先转 float64 导致整数精度损失。

默认不访问外部 `$ref`。确需外部引用时向 New 注入按 Scope 授权的 Loader；Loader 必须返回不可变且版本固定的资源，遵守 context，限制来源与大小。缓存键包含完整 Scope、工具版本及 Schema 内容；缓存随 Validator 生命周期存在。租户特别多或版本频繁变更时，宿主应按生命周期重新建立 Validator。校验不会自动授权工具。

测试：在 `tests/adapters/jsonschema` 中执行 `go test -race ./...`。
