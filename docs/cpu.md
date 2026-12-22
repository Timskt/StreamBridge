# 高负载时暂停新转码

标准版在 Linux 和 Windows 上支持按整机 CPU 占用控制新转码任务。低配设备可先在 YAML 顶层设置一个并发名额和 85% 的暂停阈值，重启服务后生效。

```yaml
filter_max_workers: 1
filter_cpu_limit_percent: 85
```

`filter_cpu_limit_percent` 可设置为 1–100，省略或填 0 时关闭采样。`filter_max_workers` 为 0 时只按 CPU 判断，负载恢复可能让多个任务同时开始。若要控制峰值，同时设置并发上限。

## 队列与恢复

- 启动后先建立计数基线，第一次完整间隔约为 1 秒。此前按并发上限接纳任务。随后每秒计算一次整机忙碌时间占比，向下取整。
- 达到 85% 时暂停新建滤镜和多画面拼接任务。已有转码继续运行，已有输出可以继续共享同一编码结果。原画直通无需申请转码名额。
- 降到 80% 或以下时，按申请顺序分配空闲名额。恢复阈值等于配置值减 5 个百分点，最低为 0%。中间区间维持上一次决定，减少阈值附近反复启停。
- 等待任务在获得名额前暂缓订阅上游，最后一个观看者离开时撤销申请。高负载期间，已有任务在定时场景切换、源断点或画幅变化时优先保留名额。编码器退出失败后触发重试，需要重新排队。

## 观察与排查

Web 工作台显示整机 CPU 和排队状态。状态响应的 `filter_limit` 提供 `cpu_percent`、`cpu_busy`、`active`、`waiting`、`max`。前两项为零值时省略。若新画面一直等待，先检查 `cpu_busy` 和 `waiting`，再确认并发名额与上游关键帧。

Linux 读取 `/proc/stat` 第一行汇总计数，将空闲和 I/O 等待一起计入空闲时间。容器里该值可能反映宿主机整体负载。Windows 读取 `GetSystemTimes`，从内核和用户时间总和中扣除空闲时间。采样范围包括同机其他程序，硬件编码器本身的 GPU 占用需另行观察。

连续 3 个采样间隔无效时记录警告，暂时仅按并发上限分配名额。获得下一组有效差值后自动恢复 CPU 判断。仅靠采样无法限制单个转码已经产生的负载，持续满载时可以降低模板的输出分辨率或帧率。

## 本机验证

```sh
go test -race -run 'TestCPU|TestLimiter|TestSceneWorkerTransitions' ./internal/filter
go test -run '^$' -bench '^BenchmarkCPURead$' -benchmem ./internal/filter
```

测试用可控计数覆盖阈值、恢复区间、采样失败、并发撤销和队列交接。安装 FFmpeg 后，`TestCPULiveRecovery` 还会用本地 H.264 样本验证高负载期间已有转码的断点恢复及后续帧。Linux 额外测试实际计数读取。Windows 路径已交叉编译，运行时采样仍待 Windows 主机验证。
