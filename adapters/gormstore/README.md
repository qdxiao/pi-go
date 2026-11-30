# GORM StateStore（可选模块）

核心 SDK 不依赖此模块；本模块独立依赖 GORM 与 SQLite/PostgreSQL/MySQL 驱动。

## 安装

在自己的 Go 模块中安装公开候选版（Go 1.23.7 或更新版本）：

```sh
go get github.com/qdxiao/pi-go/adapters/gormstore@v1.0.0-rc.1
```

导入 `github.com/qdxiao/pi-go/adapters/gormstore`。SQLite 使用 `go-sqlite3`，构建时需要启用 CGO 并提供 C 编译器。下面的示例会显式迁移一个本地 SQLite 文件：

```go
store, err := gormstore.Open("sqlite", "state.db?_busy_timeout=5000&_journal_mode=WAL")
if err != nil { return err }
if err = store.Migrate(ctx); err != nil { return err }
// pi.New(pi.Config{Store:store, Model:model, Executor:tools})
```

也可以调用 New(hostGormDB)，复用宿主连接。Migrate 总是显式执行；迁移期间应由宿主协调 worker，MySQL DDL 不承诺事务回滚。未来 schema 在迁移前拒绝。普通运行记录包含快照格式版本，合法旧版通过 SDK 升级规则读取。

Open 支持 sqlite/mysql/postgres；SQLite 便利入口设置单连接，跨进程竞争依赖 SQLite 事务锁和 DSN busy_timeout。数据库连接由宿主管理，从 store.DB().DB() 获得 *sql.DB 并 Close。多实例使用同一持久数据库；不能把三个数据库理解成强制部署组件。

Acquire 为无期限独占 lease，Save 校验 token、generation 与 revision，并原子更新完整快照。没有自动过期抢占。宿主确认原 worker 已停止后，可 InspectLease，然后将完整期望值传给 RevokeLease；版本已经推进会拒绝撤销。旧 token 无法保存或释放新的所有权。

ToolContext.Fence 将执行代次交给适配器；外部服务只有主动校验才能对其生效。撤销 lease 不会撤销已经发出的远端业务操作，业务幂等仍由下游保证。

StateAdmin 提供分页 ListRuns、终态 DeleteRun；删除要求无执行者且 expected revision 匹配。游标是 StorageKey 顺序，不是时间排序。没有按创建时间排序的承诺。

## 验证

测试在项目的 tests/adapters/gormstore 和 tests/recovery 独立模块中：

```sh
cd tests/adapters/gormstore
go test -race ./...
```

在仓库根目录运行下面的命令，只验证 SQLite 上的真实子进程退出和恢复，不需要模型 API 密钥或外部数据库：

```sh
go -C tests/recovery test -count=1 -run '^TestProcessDeathRemoteEffectAndResume$/^sqlite

外部数据库测试通过 PI_GO_POSTGRES_DSN 与 PI_GO_MYSQL_DSN 显式启用。必须使用专门的可丢弃测试数据库：契约与恢复夹具清空 pi_go_runs/pi_go_sessions，不应配置业务数据库。SQLite 和真实子进程恢复默认本地执行，无外部凭据要求。

当前已在本机临时 PostgreSQL 14.20、MySQL 5.7.24 与 SQLite 上执行共享契约；其他版本仍需在对应环境验证。依赖固定为支持 Go 1.23 的版本，不通过拉取最新驱动隐式提升 Go 最低版本。

参考 GORM 官方的 [事务](https://gorm.io/docs/transactions.html)、[条件更新](https://gorm.io/docs/update.html) 与 [连接驱动](https://gorm.io/docs/connecting_to_the_database.html)；CAS 使用显式条件 Updates，避免 Save 的自动 upsert 语义。

当前 Snapshot 6、Session 1、SQL Schema 2。Journal 与 Run 同文档提交；审批/预算/事件及三 SQL 真实子进程矩阵见最终 P9 记录。Open 默认静默 SQL；New 复用宿主 DB 的日志配置。参考存储为完整 JSON 文档，超长会话成本见性能实测；不是分区增量行仓库。
 -v
```

测试覆盖工具调用前退出、远端已执行但结果未保存、结果已保存后三种情况。结果不明时默认暂停；显式重试沿用同一个 `CallID`。测试中的远端服务用该 ID 去重，业务只生效一次；这不等于 pi-go 保证外部操作恰好执行一次。

外部数据库测试通过 PI_GO_POSTGRES_DSN 与 PI_GO_MYSQL_DSN 显式启用。必须使用专门的可丢弃测试数据库：契约与恢复夹具清空 pi_go_runs/pi_go_sessions，不应配置业务数据库。SQLite 和真实子进程恢复默认本地执行，无外部凭据要求。

当前已在本机临时 PostgreSQL 14.20、MySQL 5.7.24 与 SQLite 上执行共享契约；其他版本仍需在对应环境验证。依赖固定为支持 Go 1.23 的版本，不通过拉取最新驱动隐式提升 Go 最低版本。

参考 GORM 官方的 [事务](https://gorm.io/docs/transactions.html)、[条件更新](https://gorm.io/docs/update.html) 与 [连接驱动](https://gorm.io/docs/connecting_to_the_database.html)；CAS 使用显式条件 Updates，避免 Save 的自动 upsert 语义。

当前 Snapshot 6、Session 1、SQL Schema 2。Journal 与 Run 同文档提交；审批/预算/事件及三 SQL 真实子进程矩阵见最终 P9 记录。Open 默认静默 SQL；New 复用宿主 DB 的日志配置。参考存储为完整 JSON 文档，超长会话成本见性能实测；不是分区增量行仓库。
