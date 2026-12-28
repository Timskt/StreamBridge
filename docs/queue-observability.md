# 背压、慢目标与点播回收

## 读状态

同一来源的 `sources[].ps_queue` 统计原画 PS 订阅，`sources[].au_queue` 统计原始编码访问单元的订阅，包括滤镜输入、RTSP、录像和预览。各 GB 点播的 `playbacks[].queue` 跟踪当前实际订阅的 PS 队列，可覆盖原画和处理分支。源级计数无法单独指出哪个滤镜或预览最慢。队列对象的值全零时，JSON 整体省略该对象。已有的源级 `overflows`、点播 `queued_frames` 和 `queue_peak_frames` 继续提供。

排查停帧时，取同一来源和同一次点播的连续样本，按下表检查增量。切换输入后，点播深度只计新队列、峰值取各段最大值、损失计数累加。结束后深度归零，最近 64 次点播保留数值，释放所有订阅引用。

| 字段 | 口径与定位 |
| --- | --- |
| `queued_frames` | 当前等待的帧，排除已取走并正在写网络的帧。源分支汇总各订阅，因此可高于单队列峰值。TCP 等待 ACK 时只预留名额，深度为零。 |
| `peak_frames`、`peak_bytes` | 单个队列的历史高水位，字节峰值含额外保留的随机访问帧。生产端取发送前深度与字节数加此次入队量，消费者并行读取或直接接收时，这是保守上界。字节数按 PS 有效载荷或 AU 含 Annex B 起始码的长度计算。 |
| `overflows` | 本队列的三种预算超限次数之和。一次触发可丢弃多帧。多个订阅同时溢出时，分支按受影响的订阅分别计数。 |
| `frame_overflows`、`age_overflows`、`byte_overflows` | 同一次发布先判满帧，再判最早一帧的截止时间，最后判字节预算，最多命中一种。空队列也会拒绝超预算的普通预测帧。 |
| `oversized_units` | 超硬上限被拒绝的输入，分支按单元计，活跃订阅分别记一次。AU 硬上限为 8 MiB，已封装 PS 允许另加 64 KiB 头部开销。RTSP 解包时直接拒绝的 AU 仅进入源级 `oversized_access_units`。源级 `oversized_frames` 统计达到队列字节预算的帧，包含成功入队的大关键帧。 |
| `expired_frames` | 帧已被消费者取出，因队龄超限被丢弃。即使生产端已停止，TCP 写阻塞或协议握手结束后也可能发生。 |
| `dropped_frames`、`dropped_video` | 被清队、超预算拒绝、硬上限或消费过期实际丢弃的副本数及其中视频副本数。各订阅计数相加，不代表源丢包数。无编码类型的 PS 保守按视频计。切换模板主动清队、关闭订阅以及等待关键帧时跳过的预测帧均另行处理。 |
| `recovery_events` | 每次丢弃涉及视频或已有视频恢复标记时加一。普通 G.711 单包过期不要求视频恢复。一个恢复周期可含多次丢弃，实际进入恢复等待的次数见点播 `recoveries`。 |

源级旧字段 `overflows` 还包括超硬上限视频引起的逐订阅恢复。原画和滤镜输入从采集时间计算队龄。滤镜输出和临时处理预览从处理结果发布时开始计算新队列预算，保留原始采集时间。编码延迟需要结合源画面与处理结果的时间对照。TCP 慢端另看 `tcp_write_ms`、`max_tcp_write_ms`、`tcp_slow_writes` 和 `max_video_gap_ms`。单次发送成功只确认网关完成写入，播放器需独立测量像素变化和呈现间隔。

Prometheus 增加带 `branch="ps"` 或 `branch="au"` 的 `streambridge_branch_queued_frames`、`streambridge_branch_queue_peak_frames`、`streambridge_branch_queue_peak_bytes` 和 `streambridge_branch_queue_<计数名>_total`。三类溢出各自导出。未产生观测的分支不建立时间序列，每个使用过的来源分支至多 11 条。指标标签不含逐次点播标识。

## 开销与生命周期

- 采集直接复用生产端已有互斥锁和分支字节偏移环，峰值只在刷新时写入。每个订阅维护一份标量状态及可分离的引用，正常逐帧路径没有额外的定时器、协程或按帧分配。消费过期时额外加锁登记损失。
- 最后一个订阅退出时，释放该分支的订阅表和队龄环，保留标量累计值。停止后的 `QueueMonitor` 无法访问媒体、通道或 fanout。源级深度在读取状态时遍历各自订阅，单个点播只读取自身计数。统计期间没有网络写入。
- 原画及处理输出继续使用独立队列，默认每个订阅 64 帧、2048 KiB、500 ms，另允许一个达到预算的随机访问帧。视频发生缺口后等待下一可解码随机访问帧，纯音频缺口继续视频。线程调度或编解码长期落后时，队列丢弃只能限制延迟和内存，恢复出帧仍依赖输入关键帧及可用算力。

## 本机回归证据

2026-12-28，Linux amd64、Go 1.27.5、Intel Core i7-10700K。只使用本机回环、模拟 RTP/RTSP/SIP、内存管道及固定数据。

~~~sh
go test -count=1 ./internal/{media,source,gb28181,status,recording,rtspout}
go test -race -count=1 ./internal/{media,source,gb28181,status,recording,rtspout}
go vet ./internal/{media,source,gb28181,status,recording,rtspout}
go test -race -count=1 -tags=lite ./internal/{media,source,gb28181,status}
go test -race -count=1 -tags=liteweb ./internal/{media,source,gb28181,status}
go test -race -count=10 -run 'Queue|TestSnapshotJSON|TestOutputSessionTCP|TestRecorderExpired' ./internal/{media,source,gb28181,status,recording}
go test -run '^$' -bench 'Benchmark(FanoutPublish100Targets|BoundedAccessUnitFanout|ProgramMuxerBoundedFanout)$' -benchmem -cpu 1 -count=3 ./internal/media
go test -count=1 -timeout 34m -run '^TestRepeatedPlayback$' -v ./internal/gb28181 -args -playback-soak 30m
~~~

Standard 和 race 各 214 项，Lite 与 Lite-Web race 各 198 项，定向 10 轮共 230 项通过。相关包的 vet 及工作区 diff 空白检查通过。

| 测试 | 判定 |
| --- | --- |
| TestQueueStatsBranchLimitsAndRetirement、TestQueueStatsAccessUnitRejectionsAndDirectReaders、TestQueueMonitorConcurrentStop | 大关键帧与后续帧峰值、预算与硬上限分离、AU/PS 隔离、并发释放、主动清队、停止后保留标量 |
| TestSourceSnapshotQueueBranches、TestSnapshotJSON、TestMetricsExposeActiveQueueBranches | 空闲状态兼容、活动 JSON 字段、RTSP 前置拒绝计数和按分支指标 |
| TestOutputSessionTCPBackpressure、TestOutputSessionTCPStaleQueue、TestOutputSessionTCPWriteTimeout | 两订阅并发，慢端满两帧后丢两张视频，快端未丢帧。慢端读恢复后从关键帧继续并校验完整 PS/RTP。100 ms 队龄下模拟阻塞 150 ms，消费端过期 1 帧，生产端溢出 0 次。5 秒写超时回收并可再点播。 |
| TestPlaybackQueueFollowsReplacementAcrossACKAndClose | 待 ACK 换路无积压。两段已激活队列累计溢出 2 次、丢视频 5 帧，合并峰值 3 帧和 16 字节，重复查询计数稳定。 |
| TestRecorderExpiredAudioKeepsPredictiveVideo、TestQueueStatsAgeAndConsumerExpiry | 过期 G.711 不触发视频重置，录像继续保留下一预测帧，视频过期保留恢复边界。 |
| TestQueueDeadlineForProcessedMedia | 同一采集时间在原画和处理输出分支使用独立预算，分别核对视频、音频和 PS。 |

### 微基准

| 单核基准 | 修改前单次 ns/op | 本轮三次 ns/op |
| --- | ---: | ---: |
| 100 个 PS 订阅 | 6427 | 6901–7568 |
| 双订阅 AU | 279 | 265.7–271.1 |
| PS 双目标 H.264 和 G.711 A-law | 57315 | 55706–56698 |
| PS 双目标 H.265 和 G.711 μ-law | 49314 | 48495–49470 |

以上均报告 0 allocs/op。初始化缓存导致两项 PS 基准首轮均摊 13 和 5 B/op，后两轮均为 0 B/op。100 目标用例中位数 6960 ns/op，比单次历史基线高约 8.3%，包含满队列和调度开销。该结果用于追踪热路径成本，实际多核容量、端到端时延和低配机器功耗仍需分别测试。

### 重复点播 30 分钟

模拟 SIP 每秒发起 20 次点播，合计 36,000 次，UDP 和 TCP 分别 12,000、24,000 次。每次核对 3 个不同序号和内容的 RTP/PS 视频帧，共 108,000 帧，0 次失败，0 次源队列溢出。每 200 次在 GC 后采样，含初始、SIP 事务释放及关停共 183 个样本。该负载使用小型合成帧，测量点播反复建连与销毁。

| 时间点 | live heap KiB | runtime sys KiB | RSS KiB | 文件描述符 | goroutine |
| --- | ---: | ---: | ---: | ---: | ---: |
| 初始 | 667 | 12890 | 14024 | 10 | 6 |
| 5 分钟 | 5155 | 28698 | 26896 | 10 | 6 |
| 15 分钟 | 5192 | 28954 | 27712 | 10 | 6 |
| 30 分钟 | 5257 | 28954 | 28096 | 10 | 6 |
| 采样峰值 | 5284 | 28954 | 28240 | 10 | 6 |
| 停止点播再等 33 秒 | 1269 | 28954 | 27680 | 10 | 6 |
| 关闭网关后 | 1238 | 28954 | 24776 | 9 | 2 |

SIP 事务定时器释放后，堆回落约 3.9 MiB，文件描述符和协程回到初始值。停播后的 RSS 比初始高 13,656 KiB，运行时仍保留已申请空间，活堆也比初始高 602 KiB。不同口径独立记录。尚需在现场 Windows 同时测量工作集、PrivateBytes、FFmpeg 子进程及 4K 重滤镜下的队列趋势和浏览器有效帧间隔。主备输入与断线相关证据见[主备恢复](source-recovery.md)。
