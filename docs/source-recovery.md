# RTSP 主备切换与恢复验收

## 选择与退避

在单个来源上同时配置 `url` 和 `backup_url`。连接中断时立即尝试另一路，两边连续失败时按来源重连策略退避。处于备用连接期间，网关等到首个可发布的随机访问帧再开始计算主路探测间隔，避免打断尚在等待关键帧的备用连接。

1. 默认每 30 秒执行一次主路控制探测。`primary_probe_seconds` 可设置为 5–3600 秒。每次探测在 3 秒限时内请求 DESCRIBE，检查 H.264/H.265 轨道及其 RTP 解包器配置。支持自动 OPTIONS 和认证交换。探测期间仅备用连接执行 PLAY。
2. 探测成功后，关闭备用连接，重新连接主路、SETUP、PLAY 并等待完整参数集和首个随机访问帧。这个顺序保证同一个来源始终只有一条活动拉流，也意味着试播期间存在短暂停顿。新的随机访问帧带切换标记，音视频沿用同一扩展时间线。获取有效视频之前保留上一条流公布的音轨信息。
3. 回切试播从控制请求开始计时，预算为 `min(3 × read_timeout_seconds + 自动传输预留时间, 30 秒)`。自动传输预留 3 秒，固定 TCP 或 UDP 预留 0 秒。若主路拒绝 PLAY、只有音频或连续发送缺少随机访问帧的预测视频，网关关闭失败的试播并立即重新连接备用源。总画面间隔还包括重新接入备用源、等待随机访问帧和下游解码所需的时间。
4. 若回切后主路未能持续输出视频至少 5 秒，下一次主路探测间隔翻倍。默认依次为 30、60、120、240、300 秒，配置大于 300 秒时保持用户指定的更长间隔。主路稳定输出后恢复正常探测周期。备用源断开、超时或超过首画期限时，主备交替重连优先于定时探测。

## 首画等待和断流恢复

记读取超时 `R = read_timeout_seconds`，默认 10 秒。普通连接的首画等待从 PLAY 成功开始计时。自动传输最初选择 UDP 时，启动预算另加 gortsplib 的 UDP 转 TCP 预留时间，当前为 3 秒。

| 当前输入 | 换路或重连条件 |
| --- | --- |
| 只有音频或 RTCP，未收到视频包 | 等待 R 和自动传输预留时间。 |
| 主备地址不同，普通连接持续收到预测帧、参数集或不完整视频 | 等待完整参数集和可发布的随机访问帧。每次收到视频包可续等 R，最迟在 `max(R, min(5 × R, 30 秒))` 加自动传输预留时间后换路。主路冷启动、备用接入、故障后重连均适用。 |
| 单地址，首画前持续收到视频包 | 每次视频包可续等 R，允许等待长 GOP。 |
| 从已出画的备用源定期试播主路 | 使用上文第 3 条从控制请求开始计算的试播预算。 |
| 首画后视频中断 | 从最后一张有效视频画面开始，达到 R 时重连。后续音频、RTCP 或不能发布的预测帧均无法延长等待。 |

主备首次接入时，固定 TCP、默认 R 下允许等待首画 30 秒。两路都无法起播时沿用交替重连和退避。若相机正常 GOP 也可能超过 30 秒，需把 R 设到足以覆盖正常 GOP 和网络抖动，并核对自动回切的独立 30 秒上限。一次回切试播仍可能打断正在播放的备用画面，失败后按第 4 条延迟下次尝试。

gortsplib v5.7.1 按 Unix 整秒记录 TCP 和 UDP 最近来包时间。跨过整秒后，底层检查可能把刚到的包判为已过去一秒。拉流客户端为这个误差预留一秒，底层传输超时和共用该参数的拨号、RTSP 请求等待上限为 R + 1 秒。网关视频看门狗仍按单调时钟精确计 R，首画期限与回切试播预算按上表计算。单独的主路 DESCRIBE 探测限时仍为 3 秒。调整只增加一个连接级时长值。

## 切换期间的滤镜恢复

备用画面尺寸可能容不下主路使用的遮罩。校验失败时滤镜停止出流，已配置 `placeholder_seconds` 的分支可重复发送全黑 IDR。每次重试都从新的随机访问帧读取尺寸，重新检查遮罩并生成受保护画面。退避期间释放编码名额和输入订阅。

当 `url` 和 `backup_url` 不同时，RTSP 拉流器完成 SETUP、即将向另一路发送 PLAY 时通知正在退避的滤镜。第一次连接、同一路径重试和单独的 DESCRIBE 探测均不触发。通知只提示输入可能发生变化，实际恢复还要等 PLAY 成功、编码名额和完整关键帧。

滤镜重试依次等待 1、2、4、8、15 秒，日志里的 `delay` 是原定等待时间。一次切换最多缩短当前一次等待，最早在本次失败满 1 秒后重新排队。若切换发生时已满 1 秒，滤镜可以立即排队。后续失败继续原有的指数退避。多个模板共用一次通知，各自在编码队列末尾等待。最后一名观看者离开后退出等待。通知不维持拉流需求，如果按需源先进入休眠，要等下一次实际订阅才重新连接。

## 运行观测与成本

- `primary_probe_attempts`、`primary_probe_failures`、`primary_probe_last_success_unix_ms` 只反映主路控制探测。结合 `using_backup`、`state`、`video_frames`、`last_frame_seconds` 和 `retries` 判断主路是否持续出帧。失败试播日志含连续失败次数和下次探测间隔。
- `max_input_gap_ms` 记录一次持续拉流期间相邻有效视频帧的最大间隔，包含同一拉流周期内的断线、切备用和回切。按需休眠再启动时，不把休眠时长计入帧间隔。
- 正常直通每路仍只有一条媒体连接。每条备用连接最多一个等待探测的 goroutine、一个探测定时器和一个短时控制客户端。普通主备接入在原视频看门狗里比较首画期限，只保存连接级时间值。回切试播增加一个启动期限定时器，首个随机访问帧成功发布或连接关闭时停止。每帧、每目标均无需创建新的探测 worker 或定时器。
- 每个 Fanout 增加一个指针。仅主备地址不同的来源记录当前路径，且仅在出现长退避的滤镜时分配一次性通知通道。每个来源至多持有一个通道，切换时关闭后释放，无需保留订阅者、关键帧或媒体队列。每个失败分支复用自己的重试定时器。通知和重试都在现有协程执行，正常帧路径没有额外加锁或分配。
- 已启用压缩历史缓存且来源持续拉流时，无观看者也保留 G.711 音频。音视频共用历史缓存原有时长、字节及帧数上限。关闭历史且没有观看者时继续跳过音频解码和封装。

## 本机验证

### 2027-01-02 主备变更分辨率时的 GB 遮罩和恢复

本机 Standard 网关接入两个 RTSP/TCP 测试源，使用同一 SIP 对话和 GB UDP 接收端。主路 H.264 为 320×192，备用为 160×96，均为 25 fps，每 20 ms 发送一包 PCMA。主路发完 20 张后中断视频 1.6 秒，期间继续发送音频。读取超时 1 秒，备用首画后 5 秒探测主路。两路按各自输入像素执行遮罩，统一编码为 160×96。

初次排查在备用稳定发包时遇到 TCP 超时，记录显示主路探测次数为零。独立的 `TestRTSPPacketTimeoutDoesNotRoundActivityToSeconds` 将测试超时缩至 150 ms，用 50 fps 合成视频跨过 gortsplib 首次检查。修复前 3 轮出现两次多余重连，修复后 race 三轮均为零。

`TestGBFailbackProtectedResolution` 在 Linux amd64、Go 1.27.5、GOMAXPROCS=2 上运行。下表为修正时间精度后、增加切换通知前的基线，每版 FFmpeg 各跑一轮 race。计数顺序为主路、备用或占位、回切主路。间隔取 RTP 视频结束标记和音频包到达时间，音画差使用同一来源的最近音频 PTS，跳过占位帧。

| FFmpeg | 遮罩 | 连续解码帧数 | PCMA 包数 | 最长视频间隔 | 最长音频间隔 | 最大音画差 |
|---|---|---|---|---|---|---|
| 4.4.2 | 两路有效 | 20 / 126 / 15 | 88 / 250 / 28 | 1084.05 ms | 84.98 ms | 19.88 ms |
| 8.0.1 | 两路有效 | 20 / 126 / 15 | 87 / 250 / 28 | 1072.27 ms | 92.66 ms | 19.88 ms |
| 4.4.2 | 备用越界 | 20 / 8 黑帧 / 15 | 87 / 0 / 29 | 1044.21 ms | 7901.19 ms | 0 ms |
| 8.0.1 | 备用越界 | 20 / 9 黑帧 / 15 | 88 / 0 / 28 | 1071.94 ms | 8298.60 ms | 19.88 ms |

每个用例把整段 RTP/PS 交给同一个解码器，逐帧检查来源色标、变化像素和遮罩。遮罩覆盖白底，验证内部黑色区域时为缩放和有损压缩预留两像素边界。各阶段从带 SPS、PPS 的 IDR 开始，RTP 序号连续、时间戳及视频 PES 的 PTS/DTS 递增。主路 PLAY 两次，备用一次。BYE 后检查编码 PID、名额和订阅，网关关闭后检查两台测试摄像机的会话归零。

当 32×32 遮罩的左上角在 (224, 16) 时，备用源宽度不足。启用 `placeholder_seconds: 1` 后，接收端看到全黑 IDR，收不到备用音频。旧实现中主路探测成功后仍需等下一次编码重试及关键帧。表中约 8 秒的静音包含这段等待，一秒一次的黑帧只反映占位发送节奏。该配置允许来源空闲 8 秒，跨过本次退避仍可维持主备探测。

为定位恢复延迟，在旧实现上增加两个测点。终点取接收端第一张回切后受保护画面的 RTP 到达时刻，解码后以像素确定所属阶段。起点分别取主路 PLAY 返回时刻和主路首个有效 IDR 的接收时刻。FFmpeg 4.4.2 越界用例复现两个延迟为 2876.60 和 2864.12 ms，最长静音为 7924.25 ms。

提前复检时还发现占位和编码器启动可能交错。FFmpeg 已启动但未输出时，最后一张黑帧可能把运行状态写成 `standby`，使依赖首画的出现规则等不到恢复。现在第一张受保护画面写出后恢复 `encoding` 并唤醒规则观察者。`TestProcessingFirstPictureSupersedesLateStandby` 固定这个事件顺序，在旧版复现 `standby, visible=false`，修复后 race 通过 20 轮。

两处修复一起生效后，同一配置每版 FFmpeg 各跑三轮 race，每轮覆盖两种遮罩。下表前两个时间列是三轮恢复延迟的范围，最后两列是三轮中最长的相邻到达间隔，单位均为毫秒。

| FFmpeg | 遮罩 | 每轮主路 / 备用或占位 / 恢复 | PLAY 至保护画面 | 输入 IDR 至保护画面 | 最长视频间隔 | 最长音频间隔 |
| --- | --- | --- | --- | --- | --- | --- |
| 4.4.2 | 两路有效 | 20 / 126 / 15 | 55.34–78.99 | 41.99–67.43 | 1093.11 | 106.61 |
| 8.0.1 | 两路有效 | 20 / 126 / 15 | 57.77–77.30 | 44.23–67.79 | 1089.73 | 90.57 |
| 4.4.2 | 备用越界 | 20 / 6 黑帧 / 15 | 52.67–75.30 | 39.22–61.59 | 1061.15 | 5102.37 |
| 8.0.1 | 备用越界 | 20 / 5–6 黑帧 / 15 | 50.14–68.03 | 36.78–57.53 | 1076.15 | 5097.78 |

12 个对话各自保持至 BYE，共实解 1211 帧，含 35 帧黑色占位，校验 2892 包 PCMA。越界期间备用音频为零，约 5.1 秒静音包含主路探测间隔。按同源有效画面计，最大音画差为 19.88 ms。每组结束均核对订阅、编码名额、PID 和模拟相机连接回收。另用 4.4.2 跑一轮 Standard 通过。`TestRTSPSourceReturnsToRecoveredPrimaryWithoutResettingTimeline` 核对换路通知和探测不误触发，Standard race 三轮、Lite 和 Lite-Web race 各一轮通过。

`TestInputPathRetryDeadlines` 和 `TestInputPathRetrySharesNotificationAndQueuesFairly` 使用 Go 虚拟时钟与故意不完整的 SPS，验证同路重连、连续反复切换、退避上下限、临近截止时换路、双模板同时恢复、旧排队者优先、CPU 高负载暂停准入和最后观看者退出。两项 race 各通过 20 轮。

网关限一个编码名额，队列为 16 帧、512 KiB、500 ms。正常切换三次启动编码器，备用越界时两次启动。两组均使用单线程生成和校验，网关 FFmpeg 沿用实际运行参数。业务摄像机的视野差异、输出尺寸也变化的接收端、真实平台解码及 Windows 部署需要另验。

同机 i7-10700K 复测三轮内存扇出，双订阅者 AU 为 259.5–268.0 ns/op，0 B/op。PS 每组 25 张视频和 50 包音频，H.264 + G.711A 为 57.62–58.13 μs，H.265 + G.711U 为 49.64–52.22 μs，首轮分别为 90 和 38 B/op，后两轮均为 0 B/op。所有微基准均报告 0 allocs/op。

```sh
go test -p 1 -race -count=3 -run '^TestRTSPPacketTimeoutDoesNotRoundActivityToSeconds$' ./internal/source
go test -p 1 -race -count=20 -run '^Test(InputPathRetry|ProcessingFirstPictureSupersedesLateStandby)' ./internal/filter
go test -p 1 -race -count=3 -run '^TestRTSPSourceReturnsToRecoveredPrimaryWithoutResettingTimeline$' ./internal/source
go test -p 1 -race -count=3 -v -run '^TestGBFailbackProtectedResolution$/^H264$' ./internal/app
```

### H.265 主备输入与 H.264 受保护输出

`TestGBFailbackProtectedResolution/H265` 使用 FFmpeg 的 libx265 构造两台回环 RTSP/TCP 摄像机。主路 320×192，备用 160×96，都使用 HEVC Main、8 位 4:2:0、25 fps、10 帧闭合 GOP、无 B 帧。沿用上节的视频中断、连续 PCMA、5 秒主路探测、遮罩坐标和单编码名额。与 `H264` 子用例共用同一套 GB UDP 接收与逐帧解码检查。

- 核对网关实际接收的编码、位深、分辨率和重试次数。备用越界期间仍检查网关已接入备用视频。
- 每个输出 IDR 都要有自己的 PS 流映射，视频为 H.264，音频为 G.711 A-law。SPS 校验 160×96、8 位。占位期间沿用相同流声明，只发黑帧。按已解码的色标和亮度确定各段边界，核对遮罩和动态像素。
- 同一 SIP 对话从 ACK 保持至 BYE，核对 SSRC、RTP 序号及时间戳、PES 的 PTS/DTS。连续画面段内，在 90 kHz 时基下视频每帧前进 3600 个刻度，PCMA 每包前进 1800 个刻度。黑帧占位时间段需完全静音。段内最长间隔单独统计，跨段最长间隔包含 1 秒断流判断和占位。
- 约每秒采样一次工作中的滤镜进程和 Go 测试进程。后者还包含模拟摄像机、信令、PS 接收缓存及测试断言。BYE 后检查 PID、滤镜输入队列、媒体订阅、占用和等待中的编码名额，关停后检查两台摄像机的 RTSP 会话。

2027-01-02 UTC，Linux amd64、Go 1.27.5、GOMAXPROCS=2、i7-10700K。两个 FFmpeg 版本各三轮 race，H.265 与 H.264 各 12 个对话全部通过。下表列出 H.265 的结果，单位为毫秒。ACK 至首画、回切 PLAY 及输入首个 IDR 至保护画面取各轮范围，间隔取三轮最大值。

| FFmpeg | 遮罩 | ACK 至首画 | 回切 PLAY 至保护画面 | 输入 IDR 至保护画面 | 最长段内视频间隔 | 最长跨段视频间隔 | 最长音频间隔 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 4.4.2 | 两路有效 | 58.35–59.57 | 60.12–132.00 | 45.74–118.99 | 79.69 | 1090.75 | 134.24 |
| 8.0.1 | 两路有效 | 57.85–128.35 | 74.06–81.65 | 61.33–72.00 | 44.02 | 1095.50 | 119.61 |
| 4.4.2 | 备用越界 | 59.83–61.62 | 54.32–79.85 | 39.95–66.38 | 42.46 | 1058.40 | 5106.60 |
| 8.0.1 | 备用越界 | 57.83–60.75 | 64.45–228.23 | 52.78–213.77 | 41.86 | 1056.85 | 5254.66 |

H.265 输入组共解码 1212 张画面，校验 2893 包 PCMA。两路遮罩都有效时，每轮解出主路 20、备用 126、恢复主路 15 张。备用遮罩越界时，每轮解出主路 20、黑色占位 6、恢复主路 15 张，静音包含 5 秒的探测周期。H.264 对照组同样解出 1212 张，校验 2898 包 PCMA，段内最长视频间隔 49.86 ms，回切 PLAY 至保护画面最长 79.05 ms。两组按同源有效画面统计的最大音画差均为 19.88 ms。

另用 Standard 普通构建单独测 H.265。两个 FFmpeg 版本各运行一次后再各复测两轮，共 12 个对话通过，解码 1212 张，校验 2905 包 PCMA。段内最长视频间隔 42.15 ms。4.4.2 首轮两种遮罩的回切 PLAY 至保护画面耗时分别为 468.37、494.45 ms，后两轮为 56.27–77.51 ms。8.0.1 三轮为 54.41–82.61 ms。4.4.2 首轮两路遮罩有效时，滤镜记录从启动编码器到首画耗时 447 ms。两个较慢样本的具体诱因待复核。

普通构建的采样峰值如下。CPU 以单核为 100%，RSS 单位为 MiB。越界用例的 FFmpeg 进程未取得同一 PID 的连续两次 CPU 采样，表内 FFmpeg CPU 仅覆盖两路都能编码的用例。下列数值来自小分辨率、短时、回环测试，另需在实际负载下测进程生命周期、长时内存和接收端渲染。

| 版本 | 测试进程 CPU | 测试进程 RSS | FFmpeg CPU | FFmpeg RSS |
| --- | --- | --- | --- | --- |
| 4.4.2 | 3.2% | 32.43 | 1.6% | 48.74 |
| 8.0.1 | 2.8% | 33.25 | 1.6% | 55.09 |

按版本将相应 FFmpeg 目录放在 PATH 首位，确认具有 libx264 和 libx265。用例只在 Standard 运行。上述版本的 Windows amd64 与 Linux ARMv7 app 测试程序已交叉编译。小分辨率 Main10 含 B 帧的回切见下一节。

```sh
go test -p 1 -race -count=3 -timeout=3m -v -run '^TestGBFailbackProtectedResolution$' ./internal/app
go test -p 1 -count=1 -v -run '^TestGBFailbackProtectedResolution$/^H265$' ./internal/app
go test -p 1 -count=2 -v -run '^TestGBFailbackProtectedResolution$/^H265$' ./internal/app
```

### HEVC Main10 与 B 帧的主备切换

2027-01-02 UTC，基于 `c756713` 的 Standard 专项。在 Linux amd64、i7-10700K、Go 1.27.5 上将 Go 测试进程与所有子进程固定在同一逻辑核，设置 `GOMAXPROCS=1`。合成和核验使用单线程，网关滤镜沿用实际启动参数，最多占用一个编码名额。两台回环 RTSP/TCP 摄像机分别生成 320×192 和 160×96 的 25 fps HEVC Main10，音频为 8 kHz 单声道 PCMA。沿用上节 1 秒断流判断、5 秒主路探测、两种遮罩坐标和固定的 160×96 H.264 输出。

- 测试用内存 MPEG-TS 保留合成相机的原始时间戳。两个分辨率均由 ffprobe 实际解出每组 10 帧中 6 张 B 帧。按 DTS 顺序通过 RTP 发送，RTP 时间戳取展示时刻，每组有 6 次 PTS 向后跳。网关从两路实际输入读取的 HEVC profile_idc 为 2，位深为 10。
- 编码前在图像下方用四个黑白格标出组内帧号。接收端收齐一个对话的 PS 后交给一个解码器，逐帧检查来源色标、白底遮罩、展示顺序和像素变化。每次切换后的第一张有效画面从 0 开始，连续段内依序循环到 9。视频 RTP 时钟每帧增加 3600，PCMA 每包增加 1800，跨段核对递增的 RTP 时间戳、PES 时间戳、SSRC 和连续序号。黑色占位帧逐像素检查，整个占位区间检查静音。
- 每个用例只建立一个 SIP 对话。BYE 后检查原点播编号以 `bye` 结束，活动会话数、队列深度、上下游订阅、编码 PID、编码名额与等待数归零。网关关闭后检查主备两端 RTSP 会话归零。

FFmpeg 4.4.2 和 8.0.1 各跑两轮 race 和一轮普通构建，每轮含两种遮罩。12 个 Main10 对话全部通过，共解码 1,176 张，含 36 张黑色占位，检查 2,832 包 PCMA，越界期间备用音频为 0 包。

两路遮罩都有效时每通解出主路 18、备用 124、回切主路 15 张，编码器共启动 3 次。备用越界时每通解出主路 18、全黑 6、回切主路 15 张，编码器共启动 2 次。主路中断前发送了 20 张，输出到第二组的帧号 7。切换时直接终止旧编码进程，旧分支末尾的 2 张没有补发。各有效段内的帧号连续。按同源每张有效画面找最近音频 PTS，最大差值 19.88 ms。

下表单位为毫秒。时延终点取对应已解码画面最后一个 RTP 分片到达时刻。前三列时间为三轮范围，间隔列取三轮最大值。全程含断流判断和黑帧占位，越界时的静音包含 5 秒主路探测周期。

| FFmpeg | 遮罩 | ACK 至首画 | 回切 PLAY 至保护画面 | 输入 IDR 至保护画面 | 最长段内视频间隔 | 最长全程视频间隔 | 最长音频间隔 |
| --- | --- | --- | --- | --- | --- | --- | --- |
| 4.4.2 | 两路有效 | 105.41–105.79 | 90.12–98.17 | 83.12–84.79 | 45.45 | 1108.23 | 130.90 |
| 4.4.2 | 备用越界 | 104.66–106.53 | 86.59–99.08 | 84.22–84.56 | 44.03 | 1080.40 | 5123.84 |
| 8.0.1 | 两路有效 | 105.80–106.96 | 99.10–483.06 | 84.71–85.01 | 82.63 | 1107.23 | 490.03 |
| 8.0.1 | 备用越界 | 107.12–107.41 | 91.78–101.44 | 84.42–87.01 | 80.65 | 1041.41 | 5127.59 |

最长一次回切从 PLAY 到输入 IDR 为 398.05 ms，接近一个 400 ms GOP。IDR 到受保护画面为 85.01 ms。普通构建每秒采样的 Go 测试进程 CPU 峰值为单核 2.6%，RSS 峰值 33.23 MiB，包含合成相机、SIP 对端、网关、接收缓存和测试开销。滤镜子进程单独统计，4.4.2 和 8.0.1 的 RSS 峰值分别为 49.37 和 56.02 MiB，兼容遮罩时单核 CPU 峰值分别为 2.4% 和 2.6%。越界时同一 PID 的样本不足以计算 CPU 峰值。

同一帧号检查也覆盖原有 H.264 和 HEVC Main 8 位无 B 帧输入。两个 FFmpeg 版本各跑一轮 race，两种编码各 4 个对话均通过，合计解码 807 张，检查 1,935 包 PCMA。该增量仅修改回环测试与文档。4K 主备切换、现场摄像机与平台、播放器实际渲染间隔和长期资源趋势待验。

复测时在 PATH 首位选择同版本的 ffmpeg、ffprobe，需要带 10 位支持的 libx265 和 libx264。下列 Linux 命令按本机使用逻辑核 5，其他机器按可用 CPU 编号调整。第一条包含全部三个编码用例。

```sh
GOMAXPROCS=1 taskset -c 5 go test -p 1 -race -count=1 -timeout=4m -v -run '^TestGBFailbackProtectedResolution$' ./internal/app
GOMAXPROCS=1 taskset -c 5 go test -p 1 -race -count=1 -v -run '^TestGBFailbackProtectedResolution$/^H265-Main10-B$' ./internal/app
GOMAXPROCS=1 taskset -c 5 go test -p 1 -count=1 -v -run '^TestGBFailbackProtectedResolution$/^H265-Main10-B$' ./internal/app
```

### 等待保护画面时释放输入队列

2027-01-02，Linux amd64。`8e96301` 的全量 race 中，`TestGBFailbackProtectedResolution/H265-Main10-B/mask-at-224` 遇到 9 次队列溢出。已停止的解码器在首次生成黑色占位图期间还持有相机订阅。只将生成黑图的子进程延后 580 ms，修改前可复现 3 次溢出。现在结束解码后先取消订阅，再用原编码名额生成占位图，生成结束或取消后归还名额。`TestStandbyGenerationReleasesInputButKeepsSlot` 用阻塞子进程核对输入读者归零、其他模板等待和终止后名额归还。

同一延迟夹具在 FFmpeg 4.4.2、8.0.1 下各三轮 race 通过，合计 228 张画面和 670 包 PCMA，最长画面间隔 1.668 s，最长静音 5.545 s。每轮都核对黑帧期间零音频、同一 SIP 对话、恢复后遮罩和逐帧时间戳。延后生成占位图会增加首次看到黑帧的等待时间。

正常速度复测中，4.4.2 的一次合法遮罩（`mask-at-16`）在主路回切时从输入 IDR 到首张受保护画面用了 1886.84 ms，超过 1 秒门槛。该次启动进程到共享输出耗时 1883 ms，未走占位图逻辑。现有数据无法确定等待的具体原因。保留原时限重测两版 Main10，12 通均通过，共解码 1176 帧和 2821 包 PCMA，IDR 至受保护画面 82.61–89.96 ms，最长跨段间隔 1112.48 ms，同源最近音画差最多 19.88 ms。

### 2027-01-02 主备首画期限与连续解码

Linux amd64、Go 1.27.5、GOMAXPROCS=2，回环 RTSP/TCP 使用单调时钟测量实际经过时间。读取超时设为 2 秒的一次复现实验中，主路持续发送预测帧和 G.711。修复前，经过 12 秒仍停留在 `waiting_keyframe`，输入 100632 字节、视频帧 0、重试 0。修复后 10.002 秒时备用源收到 PLAY，随后网关收到带参数集的随机访问帧。这个间隔测到备用 PLAY，不含后续完整解码耗时。

| 回归 | 观测 |
| --- | --- |
| `TestRTSPStartupWithUnusablePrimary` | 测试把 R 缩短为 120 ms。纯音频约 1 个 R 触发切备用，持续预测帧约 5 个 R。两名订阅者共用同一份带 SPS/PPS 的 PS 首帧。跟踪器核对同时 PLAY 峰值 1，退出后会话与控制连接归零。 |
| `TestRTSPLongGOPBeforeFirstFrameDeadline`、`TestRTSPBackupMustPublishBeforeProbingPrimary` | 480 ms 后首个 IDR 能启动单路与主备，两者无重连。另测备用源一直发送预测帧，450 ms 内无主动探测，600 ms 期限到达后通过正常交替重连恢复主路。 |
| `TestRTSPReconnectAfterPredictiveOnlyBackupDecodesSharedPS` | 主路输出 24 帧后断开，备用源始终只有预测帧与音频，主路重连后再取 12 帧。双订阅者共享 PS，合计 36 帧在单次解码中逐帧检查灰度像素变化，跨重连 PTS/DTS 递增。R 为 120 ms，FFmpeg 4.4.2 三轮最大输入间隔 636–638 ms，8.0.1 三轮 638–640 ms。每轮在两个 G.711 采样点测得最大音画时差不超过 3.22 ms，长时音频漂移仍待验证。 |
| `TestRTSPFailbackDecodesChangingVideoAtDifferentResolutions` | 160×96 与 320×180 分别解码 10 帧和 12 帧。FFmpeg 4.4.2 三轮最大输入间隔 48–52 ms，8.0.1 三轮 47–51 ms。 |

两个包的 Standard、race、Lite 和 Lite-Web 测试使用 FFmpeg 4.4.2。两个像素用例另用 FFmpeg 8.0.1 重跑，切换版本时将对应的可执行文件目录置于 PATH 首位。上述帧间隔来自网关输入时间戳，平台及浏览器显示仍待实测。

~~~sh
go test -p 1 -count=1 ./internal/source ./internal/media
go test -p 1 -race -count=1 ./internal/source ./internal/media
go test -p 1 -race -tags=lite -count=1 ./internal/source ./internal/media
go test -p 1 -race -tags=liteweb -count=1 ./internal/source ./internal/media
go test -p 1 -race -count=3 -v -run '^TestRTSP(ReconnectAfterPredictiveOnlyBackupDecodesSharedPS|FailbackDecodesChangingVideoAtDifferentResolutions)$' ./internal/source
go vet ./internal/source ./internal/media
~~~

同机 PS 复用和弱网回归使用以下命令。GB 阻塞与截止时间用例包含 Go `synctest` 虚拟时钟和本机管道，验证慢端隔离、原截止时间、UDP 序号回绕及重绑后可解码恢复，七项各三轮通过。微基准在 i7-10700K 上连续三次，双目标的每组 25 帧视频和 50 个音频包，H.264 + G.711A 为 56.67–58.36 μs，H.265 + G.711U 为 49.47–52.64 μs，预热后均为 0 B/op。128 KiB PS 回放池化写入为 4.28–5.02 μs、0 allocs/op，单独持有载荷为 13.28–14.22 μs、3 allocs/op。基准仅覆盖内存封装和队列，未测网络吞吐。

~~~sh
go test -p 1 -race -count=3 -run '^Test(MediaWindowBlockedPeerAndDecodedRecovery|OutputSessionTCPStaleQueue|PlaybackQueueFollowsReplacementAcrossACKAndClose|ReloadSwitchesHealthyDialogWhileTCPWriteIsBlocked|TCPPartialProgramStreamRecoveryDecodesWithoutReset|TCPPartialProgramStreamRecoveryHonorsOriginalDeadline|UDPPartialProgramStreamRecoveryAcrossSequenceWrap)$' ./internal/gb28181
go test -p 1 -count=3 -run '^$' -bench '^Benchmark(ProgramMuxerBoundedFanout|PSReplayWrite|BoundedAccessUnitFanout)$' -benchmem -benchtime=150ms ./internal/media
~~~

### 2026-12-28 回切试播与历史音频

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

上述历史观测未测量接收端渲染延迟。本机 HEVC 跨分辨率切换见[主备输入与受保护输出](#h265-主备输入与-h264-受保护输出)。现场摄像机主备 GOP、不同视野的隐私遮罩、编码器和平台播放器的持续解码仍待验证。

来源 `ps_queue`、`au_queue` 与点播 `queue` 的字段口径、主备重连后如何判断慢端丢帧，以及 30 分钟本机快速点播的资源采样见[背压与回收](queue-observability.md)。
