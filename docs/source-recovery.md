# RTSP 主备切换与恢复验收

## 选择与退避

在单个来源上同时配置 `url` 和 `backup_url`。连接中断时立即尝试另一路，两边连续失败时按来源重连策略退避。处于备用连接期间，网关等到首个可发布的随机访问帧再开始计算主路探测间隔，避免打断尚在等待关键帧的备用连接。

1. 默认每 30 秒执行一次主路控制探测。`primary_probe_seconds` 可设置为 5–3600 秒。每次探测在 3 秒限时内请求 DESCRIBE，检查 H.264/H.265 轨道及其 RTP 解包器配置。支持自动 OPTIONS 和认证交换。探测期间仅备用连接执行 PLAY。
2. 探测成功后，关闭备用连接，重新连接主路、SETUP、PLAY 并等待完整参数集和首个随机访问帧。这个顺序保证同一个来源始终只有一条活动拉流，也意味着试播期间存在短暂停顿。新的随机访问帧带切换标记，音视频沿用同一扩展时间线。获取有效视频之前保留上一条流公布的音轨信息。
3. 回切试播从控制请求开始计时，预算为 `min(3 × read_timeout_seconds + 自动传输预留时间, 30 秒)`。自动传输预留 3 秒，固定 TCP 或 UDP 预留 0 秒。若主路拒绝 PLAY、只有音频或连续发送缺少随机访问帧的预测视频，网关关闭失败的试播并立即重新连接备用源。总画面间隔还包括重新接入备用源、等待随机访问帧和下游解码所需的时间。
4. 若回切后主路未能持续输出视频至少 5 秒，下一次主路探测间隔翻倍。默认依次为 30、60、120、240、300 秒，配置大于 300 秒时保持用户指定的更长间隔。主路稳定输出后恢复正常探测周期。仅当备用源本身断开时，主备交替重连优先于定时探测。

普通首次连接和备用连接收到持续视频包时，保留长 GOP 等待。自动传输最初选择 UDP 而未收到媒体时，视频看门狗会给 gortsplib 预留切换到 TCP 的时间。首帧之后始终按最后一次有效视频更新时间检查 `read_timeout_seconds`，音频和 RTCP 不能推迟视频故障恢复。

## 运行观测与成本

- `primary_probe_attempts`、`primary_probe_failures`、`primary_probe_last_success_unix_ms` 只反映主路控制探测。结合 `using_backup`、`state`、`video_frames`、`last_frame_seconds` 和 `retries` 判断主路是否持续出帧。失败试播日志含连续失败次数和下次探测间隔。
- `max_input_gap_ms` 记录一次持续拉流期间相邻有效视频帧的最大间隔，包含同一拉流周期内的断线、切备用和回切。按需休眠再启动时，不把休眠时长计入帧间隔。
- 正常直通每路仍只有一条媒体连接。每条备用连接最多一个等待探测的 goroutine、一个探测定时器和一个短时控制客户端。回切试播增加一个启动期限定时器，首个随机访问帧成功发布或连接关闭时停止。每帧、每目标均无需创建新的探测 worker 或定时器。
- 已启用压缩历史缓存且来源持续拉流时，无观看者也保留 G.711 音频。音视频共用历史缓存原有时长、字节及帧数上限。关闭历史且没有观看者时继续跳过音频解码和封装。

## 本机验证

2026-12-28，Linux amd64、Go 1.27.5，测试仅连接回环地址。

已运行并通过以下回归，像素解码测试需要本机 FFmpeg、lavfi 和 libx264。

~~~sh
go test -count=1 ./internal/source
go test -race -count=5 ./internal/source
go test -race -tags=lite -count=1 ./internal/source
go test -race -tags=liteweb -count=1 ./internal/source
go vet ./internal/source
~~~

| 测试 | 观测 |
| --- | --- |
| TestRTSPPrimaryTrialBacksOffAfterUnusablePlayback | 依次模拟主路拒绝 PLAY、仅输出 G.711、持续发送预测帧，最后正常恢复。测试缩短探测间隔为 50 ms、读取超时为 180 ms。核对四次试播间隔至少 50、100、200、400 ms，重新接入备用源后等待时间逐级增长。视频恢复附带 SPS/PPS，PS 的 PTS/DTS 严格递增。测试结束会话和控制连接归零，活动 PLAY 峰值为 1。 |
| TestRTSPBackupMustPublishBeforeProbingPrimary | 备用源持续发送预测帧，在首个随机访问帧前不会触发主路探测。 |
| TestRTSPAutoTransportFallsBackBeforeVideoWatchdogExpires | 自动传输先建立 UDP、媒体被模拟丢弃，800 ms 读取超时下成功切换 TCP 并收到带参数集的关键帧，外层重连次数为 0。 |
| TestRTSPFailbackDecodesChangingVideoAtDifferentResolutions | FFmpeg 本机生成两路 H.264 测试画面，经过 fake RTSP 和网关 PS 封装后，按切换分段实际解码灰度像素。两次定向 race 均收到 160×96 的 10 帧和 320×180 的 12 帧，每段相邻帧像素都有变化，输入最大间隔均为 47 ms。分段解码仅确认每段独立可解码与内容变化，接收端是否能在一个解码会话中变更参数需现场核验。 |
| TestRTSPHistoryIncludesG711WithoutLiveReaders | 无实时订阅者时校验缓存中 G.711 A-law 内容、20 ms 音频时间间隔和音画时间戳偏差不超过 20 ms。 |

现场摄像机主备 GOP、HEVC 跨分辨率切换、不同视野的隐私遮罩、编码器和平台播放器的持续解码仍待验证。以上观测未测量接收端渲染延迟。

来源 `ps_queue`、`au_queue` 与点播 `queue` 的字段口径、主备重连后如何判断慢端丢帧，以及 30 分钟本机快速点播的资源采样见[背压与回收](queue-observability.md)。
