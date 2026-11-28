# 5000 会话并发压测

从 pi-go 根目录构建（正式测量使用普通优化构建，不使用 race）：

```sh
go -C tests/tutorial build -o /tmp/pi-go-load5000 ./load5000
/tmp/pi-go-load5000 -store memory -model-ms 1000 -tool-ms 100 -out /tmp/memory.json
/tmp/pi-go-load5000 -store sqlite -model-ms 1000 -tool-ms 100 -out /tmp/sqlite.json
# 对照：仍然5000任务同时到达，只有64个Run同时执行，延迟包含排队
/tmp/pi-go-load5000 -store sqlite -workers 64 -out /tmp/sqlite64.json
```

每个场景独立进程；默认5000个不同Session、各一个Run，预创建Session后，5000个goroutine通过同一个屏障开始。每Run：2 KiB输入、两次模拟模型、一次512字节工具结果、1 KiB最终回答。模型/工具是可取消定时等待，不访问真实API，也不模拟网络连接和供应商限流。默认不注入JSON Schema适配器、自定义鉴权或前端流事件；内核的检查点、上下文、Session投影和Journal正常执行。

程序设 GOMAXPROCS=4、Go内存软目标6 GiB；不等同于4核/8 GiB的硬隔离。SQLite为GORM参考适配器、单连接、WAL和默认同步策略，其他参数不额外优化。SQLite初始建库、预建Session时间不包含在任务批次时间内；数据库/WAL/SHM体积另行记录。长历史、多Run累积场景未包含。

指标：

- DurationSeconds：屏障释放到所有调用返回；RunsPerSecond：无错误调用数/批次耗时，是一次突发批次结果，不是稳态QPS。
- 延迟：每个任务开始到Run返回，包含SDK调度、存储排队和模拟等待；workers模式还包含准入队列。百分位按排序后的最近下界索引计算，包含返回错误的调用。
- Completed/Failed：调用是否无错误返回；TerminalCompleted（新增字段）单独记录返回快照已completed的数量，不能把释放lease错误当成模型业务未完成。较早结果文件没有该字段。
- CPUSeconds：进程user+system CPU；CPUPercentOf4：CPUSeconds/批次秒数/4。并非整机占用。
- MaxRSSMiB：getrusage进程生命周期高水位，含初始化，Darwin字节/Linux KiB转换；不是只读Go堆。
- PeakHeapMiB：100ms采样及结束采样最大值，可能漏过短峰值。RetainedAfterGCMiB：保留store，执行GC后的堆。
- TotalAllocatedMiB：累计分配量，不能当成峰值内存。采样会有少量额外开销。
- MaxSteps/MaxTurns和恢复契约不做性能特例；无错误的完整工具循环才计入成功吞吐。

结果见 [results](results)，汇总见 [性能报告](性能报告.md)。不要用该结果推算DeepSeek等服务能接受5000并发，也不要直接外推x86云CPU性能。
