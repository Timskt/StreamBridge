# GB 点播时间线

平台点播黑屏时，在工作台「最近点播」按时间展开对应邀请。先检查 ACK 和关键帧，再看第二帧、距上次写出的间隔及同窗输入。每条记录只描述网关观察到的事件。接收端能否持续解码和显示，需要同时采集平台或播放器的帧内容、间隔和解码错误。

## 注册与目录确认

`GET /api/status` 的 `sources[].targets[].signaling` 按目标实例累计。新目标的第一笔交换前可省略，未发生的计数按零读取。配置替换导致新建注册时重新计数。多目标共用一个 SIP 监听，各自独立统计。

| 字段 | 计数时点 |
| --- | --- |
| `registrations` / `registration_failures` | 一轮 REGISTER 获得有效租约或最终失败。407、401、423 和重传在同一轮内，注销不计入。 |
| `keepalives` / `keepalive_failures` | 一次 Keepalive MESSAGE 收到匹配的 2xx，或交换失败、超时。`last_keepalive_unix` 为最近成功时的 Unix 秒。 |
| `catalog_queries` / `catalog_responses` / `catalog_failures` | 有效目录请求通过来源和身份检查后记查询。全部回复页均收 2xx 才计一次完整确认。队列已满或任一页发送失败计失败。 |

关闭或重配时，已取消的在途交换可能只有查询记录。查询与确认的差值也可能来自仍在发送的页。Prometheus 使用相同的目标标签，计数名加 `streambridge_` 前缀和 `_total` 后缀，最近心跳为 `streambridge_last_keepalive_timestamp_seconds`。若已有信令统计但尚无成功心跳，时间指标为 0。

## 现场定位

| 现象 | 先看什么 | 如何核对 |
| --- | --- | --- |
| 平台发起点播，记录为空 | 目标是否启用、是否到开放时段、SIP 是否到达正确网关 | 核对来源 IP、服务器 ID、注册身份、设备与通道。历史环仅保留最近 64 条，过早的邀请可能已移出。 |
| 邀请被拒绝 | `sip_status` 和 `reason` | 区分身份或通道冲突、SDP 错误、媒体地址未授权、暂停点播、资源不足和平台取消。 |
| 已应答，等待 ACK | Contact 来源、应答回程、200 重发次数 | 超时时核对监听口在此期间收到的所有 ACK。其他呼叫、错误标签或不同的 CSeq 也会产生 ACK 数据报。 |
| ACK 后迟迟无画面 | TCP 连接、首次等待、关键帧和首帧完成的时间 | 连接失败查媒体出口与对方监听。等待关键帧时对比上游输入及编码帧增长。已有关键帧并且 TCP 正在写时查写入耗时与接收窗口。 |
| 有首帧，后续停住 | 第二帧、当前视频间隔、当前音频间隔、最长已完成的视频间隔 | 当音频继续更新而视频停住，按来源、编码、GB 写出顺序核对同一采样窗。只有一路积压时对照该路队列和 TCP 写入。 |
| 切换滤镜后仍有累计帧 | 当前阶段、旧分支未完成写入、当前分支完整写帧增量 | 换绑后先等新分支随机访问帧。旧写可以在新订阅生效后才完成。当前分支首帧和整通邀请首帧可能来自不同时间。 |
| 已结束 | 结束原因和关闭时刻 | 平台 BYE、断开、关闭点播、停用平台、ACK 超时和热更新无法保留订阅分别记录。另查会话数、端口、订阅和子进程回收。 |

## 时标与归属

`playbacks[]` 按邀请倒序。`id` 由本机分配，配合 `started_unix_ms` 和网关运行期识别一次点播。`source`、`target` 是来源与目标标识。里程碑以本次 INVITE 为零点，使用进程内单调时钟，单位毫秒。值为 0 表示在首毫秒内发生，缺少该字段表示尚无该时标。对话结束后 `elapsed_ms` 固定为 `closed_ms`。

| 字段 | 含义 |
| --- | --- |
| `sdp_ms`、`transport` | 解析出媒体协商结果和 UDP 或 TCP 类型。后续地址或容量检查仍可拒绝。 |
| `answer_ms`、`sip_status`、`contact_mode`、`response_route` | 发起 200 应答的时刻、响应码、Contact 地址依据及回程选择。拒绝时省略成功应答时标。应答写失败记 `response_failed`。 |
| `response_retries`、`ack_ms`、`ack_datagrams` | 200 重发次数、匹配 ACK 的时间。仅在 ACK 超时时记录等待期间监听口收到的 ACK 数据报计数，零次可省略。 |
| `connected_ms`、`wait_keyframe_ms`、`keyframe_ms` | TCP 写端就绪、首帧前首次开始等待随机访问帧、首次开始写随机访问视频帧。直接起播时可能省略等待。 |
| `first_video_ms`、`second_video_ms`、`last_video_ms`、`closed_ms` | 整通邀请首帧、第二帧、最近一帧完整写入本机传输层的时刻和记录终止时刻。目标汇总中的同名 `first_video_ms` 以 ACK 为起点，取活动会话的最大非负值。 |
| `video_frames`、`audio_packets`、`bytes` | 整通邀请累计完整写出的视频帧、音频单元和 PS 字节。中途作废的半帧单独处理。 |
| `video_gap_ms`、`audio_gap_ms`、`max_video_gap_ms` | 分别是距最近一次完整写出视频、音频的时间，以及相邻两帧都已完成时的最长视频间隔。先检查相应计数，第一帧前看 `elapsed_ms` 和阶段。 |
| `video_pts_90k`、`video_dts_90k`、`reordered_pts`、`dts_regressions`、`audio_lead_ms` | 出口视频时钟低 32 位、展示顺序重排、解码时钟回退和写音频时相对最新视频的 PTS 差。B 帧会使 PTS 重排，正常回绕按有符号增量处理。 |
| `queue`、`recoveries`、`video_timing` | 当前排队、历史峰值和累计丢弃，在已写过画面的分支重新等待恢复的次数，以及可采样帧的处理、排队、写入耗时。最长已完成间隔后的帧有独立耗时分解，各项峰值可能来自不同帧。 |
| `tcp_write_ms`、`max_tcp_write_ms`、`tcp_slow_writes`、`tcp_failure` | 正在进行的写入耗时、含当前写入的最大值、已结束且耗时至少 100 ms 的写入次数、失败帧的 RFC 4571 进度及系统支持的连接信息。 |
| `external_decode` | 固定为 `unknown`。播放器或平台的实解证据另取。 |

## 换绑与异常结束

- `stage` 在进入 `invite`、`sdp` 后优先显示 `waiting_ack`。普通 UDP 会话可以提前输出，TCP 在确认后进入 `connecting`。符合直接起播条件时先显示 `waiting_video`。
- 媒体分支更换后，已就绪的对话立即显示 `waiting_keyframe`。当前分支完整写出一帧才显示 `first_video`，至少两帧才显示 `streaming`。同一分支刷新使已取出的帧或分批写入作废时，已有完整画面则进入 `recovering`，连续跳过预测帧只累计一次恢复。共享同一发布队列的别名变化保留进度。
- 旧分支已在写的完整帧和慢写计入整通邀请。`media_window.playbacks[]` 以 `id` 关联活动点播，通过 `filter`、`channel` 和本次快照内的目标序号识别当前画面。`previous_write` 提示仍在写旧分支。相邻两次采样都已 ACK 且目标、路由和分支代次连续时，才有 `written_frames`、`slow_writes` 和丢帧增量。字段缺失时等待下一个可比较的采样窗。
- `closed` 记录接受后的终止。`rejected` 记录邀请失败。通过 SIP 解析却缺少事务键的 INVITE，只有正文在限额内、实际源地址和注册身份按原规则匹配启用中的目标时，才为该目标计一次 `400 / identity`。此路径没有可供重传去重的事务键，按收到的数据报计数。能够建立事务的邀请仍按原规则处理，包括未匹配的 `404`。

## 读取、留存与成本

开启网关工作台后，具备整机查看权限的账号可从 `/api/status` 查看最近点播和最新同窗数据。从 `/api/diagnostics` 下载时，来源和目标在报告内改用一致的代号。点播记录省略 SIP Call-ID、标签、信令正文、地址和底层错误原文。在线同窗只保留最近一次比较，导出保留累计点播行及异常前后采样。[诊断文件与监控接口](operations.md#诊断文件与监控接口)

`run --diagnostics-file` 在启动时创建文件，约每 10 秒和正常退出时替换。每秒采样，最近最多 120 次，最近一次新告警前后各约 30 秒，每个窗口另有 16,384 条源和目标记录预算。`fleet watch` 在告警和结束时提取窗口与点播字段，保留已知阶段和故障原因，未知文本投影为 `other`。[连续故障证据](../tools/fleet/README.md#连续故障证据)

每条活动记录只保留标量、时标和队列计数器。关闭时释放计数器，全部关闭后复用只读快照，下一次 INVITE 使快照失效。切换沿用现有同步与代次信息，新增常驻任务、计时器及媒体缓存均为零。旧点播移出历史环后可继续发送，计数归属仍按原会话隔离。

2027-01-02 在 Linux amd64、i7-10700K、Go 1.27.5 上单核运行三轮。每轮诊断计数处理 25 个视频帧和 50 个音频单元，UDP 为 5.639–5.648 µs，TCP 为 7.395–7.449 µs，均为 0 B、0 次分配。一次带首、第二帧和结束时标的点播记录分配 848 B、2 次。64 个目标的完整管理器快照在 64 通活动时约 41.5–42.6 µs、82,520 B，全部关闭后约 10.8–11.5 µs、28,468 B。此处测量诊断计数和快照，套接字收发及视频处理成本另计。

```sh
go test -p 1 -run '^$' -bench '^BenchmarkPlayback(Telemetry|Snapshot)$' -benchmem -cpu=1 -count=3 -benchtime=100ms ./internal/gb28181
```

## 本机回归

| 回归 | 可复查结果 |
| --- | --- |
| `TestPlaybackStatelessInviteOnWire` | 回环 UDP 缺 CSeq 邀请记一次 400。源地址不符、目标不符和 OPTIONS 均不占此类历史。检查诊断代号、拒绝计数和零媒体订阅。 |
| `TestPlaybackStageAfterRebind`、`TestMediaWindowInflightWriteAfterRebind` | 模拟时钟下旧 TCP 写入阻塞 160 ms，换绑后完成。验证整通与新分支分开计数，新分支首帧与第二帧阶段、跨批作废、连续 RTP 序号、同一对话恢复和最终释放订阅。 |
| `TestPlaybackRebindWhileConnecting`、`TestPlaybackFirstVideoWaitAfterDiscontinuity` | 等 ACK 和 TCP 建连期间换绑保持正确阶段。直接起播在 40 ms 时首次等待，80 ms 时写出随机访问帧，重复跳过预测帧保留首次时间。 |
| `TestOutputSessionDropsFrameFlushedAfterDequeue` | UDP 在出队与首包之间刷新，立即报告等待恢复。接收端核对 3 帧的负载、序号和时间戳，恢复只计一次。 |
| `TestWatchPreservesPlaybackStatesAndCauses` | 核对 SDP、等待关键帧、超限、停用、暂停、重载退出原因及未知值脱敏。 |

相关信令、换绑、背压和巡检共 39 项定向用例在 Standard、Lite、Lite-Web 下各通过一轮，Standard 另通过 3 轮竞态检查。本次新增或强化的 6 项回归还单独通过 5 轮竞态检查。

```sh
go test -p 1 -race -count=5 -run '^Test(PlaybackStatelessInviteOnWire|PlaybackStageAfterRebind|PlaybackFirstVideoWaitAfterDiscontinuity|PlaybackRebindWhileConnecting|OutputSessionDropsFrameFlushedAfterDequeue|WatchPreservesPlaybackStatesAndCauses)$' ./internal/gb28181 ./tools/fleet
```

以上为纯 Go 回环或内存管道测试。像素解码、浏览器及交付版本的现场连续播放需按对应范围核对。[已有同窗解码与浏览器证据](verification.md#来源编码与-gb-写出同窗诊断)
