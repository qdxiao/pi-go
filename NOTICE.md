# 源码与依赖说明

本项目源码以 MIT 许可证发布，见 LICENSE。第三方依赖保留各自的许可证。

Pi 是行为参考，固定仓库/提交与文档哈希见 docs/upstream-reference.json。本实现不声称源码/会话文件/插件 API 兼容，不把上游整个项目包含进本地 Go 模块。

可选模块使用 GORM/数据库驱动、AWS SDK、Alibaba Cloud OSS SDK、JSON Schema、OpenTelemetry 及其依赖；版本与校验和由各模块 go.mod/go.sum 固定。依赖没有合并到核心模块。分发包含依赖的二进制时需随宿主分发流程保留各第三方许可证/NOTICE；源模块包包含本项目文件，第三方源码由 Go 模块系统获取。
