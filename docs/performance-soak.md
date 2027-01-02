# 媒体连续性与资源长测

2026-12-29 在 Linux amd64、Intel Core i7-10700K、Go 1.27.5、FFmpeg 4.4.2 和 Chrome 138 上运行。长测分别限制为两个逻辑 CPU，网关 GOMAXPROCS 为 2。构建来自 HEAD `28afaca` 及当时的工作区改动。GB 测试二进制 SHA-256 为 `def7b8ce50515f60105ebe5210f0c5fa29ec8f9c5a2148e148d239f119aed893`，组合长测的 Standard 网关为 `cd48d801b1639a6fffe6a4a639a6e52f05513385a8fc04762a45c33b3715b01c`。所有源、接收端及 Web 客户端均使用本机回环与合成素材。

## GB 点播与释放

单个 GB TCP 对话的一小时实时解码与阶段资源采样见[有效直播长测](verification.md#一小时实速-gb-tcp-回环)。

2027-01-02，每通更换 SIP 来源端口。原实现 1800 通留下 1742 个 UDP 地址。按事务分发后，固定与轮换端口各测 1800 通，两组 UDP 池均只保留一个本地地址。等 33 秒后两组各有 10 个文件描述符、6 个协程、0 个事务，存活堆分别为 729 和 726 KiB。关闭监听后池内均为零。[端口轮换记录](sip-port-soak.md)

`TestRepeatedPlayback` 按 50 ms 间隔建立一通 SIP 点播。UDP 后 BYE、主动 TCP 后 BYE、主动 TCP 后由对端关闭各 14,000 通。每通收到 3 个 PS/RTP 视频帧并检查序号、时间戳、载荷和会话释放。最大并发名额设为 1，因此前一通残留会导致下一通失败。35 分钟完成 42,000 通、126,000 帧，失败 0。该用例发送合成 NAL 载荷，像素解码由后面的独立用例核对。

每 200 通强制 GC 后采样，共 213 个进程样本。结束后等待 SIP 事务期限 33 秒，仍保留注册管理器，再采一次。最后注销并关闭管理器后采一次。Linux 文件描述符基线在试验进程内测量。

| 阶段 | GC 后存活堆 KiB | 运行时内存 KiB | RSS KiB | FD | 协程 |
| --- | ---: | ---: | ---: | ---: | ---: |
| 首次点播前 | 445 | 12,062 | 13,696 | 10 | 6 |
| 活动期最高采样 | 4,599 | 21,606 | 25,352 | 10 | 6 |
| 最后一通完成 | 4,586 | 21,606 | 25,316 | 10 | 6 |
| SIP 事务到期 | 635 | 21,606 | 24,764 | 10 | 6 |
| 管理器和注册关闭 | 601 | 21,606 | 20,988 | 9 | 2 |

第 10 分钟起的 151 个样本中，存活堆在 4,571–4,599 KiB。事务到期后堆对象从吞吐期中位数 46,977 个降到 2,683 个，接近首样本 2,407 个。测试进程驻留页回落慢于堆对象，RSS 的阶段数值包括测试接收端和 Go 测试运行时。

### GB TCP 同时在线的保留开销

2027-01-01 在同型号 Linux amd64 主机上，用 Go 1.27.5、GOMAXPROCS=2 对照 512 路真实回环 TCP。每个版本各启动 5 个独立进程，交替运行。两组使用相同测试与工作区，只通过编译覆盖切换 TCP EOF 探测读法。每条连接验证两帧 RTP 的顺序、时间戳与载荷，其中一路向发送端写入 4 KiB 后继续收流。第二帧读完后执行两次 GC，清掉上一代发送缓冲池再采样。半数接收端发送 FIN，另一半由会话主动取消，全部等待发送和 EOF 探测协程退出。

| 指标中位数 | io.Discard 读缓冲 | 512 B 读缓冲 |
| --- | ---: | ---: |
| 在线 GC 存活堆增量 MiB | 6.02 | 2.26 |
| 在线运行时内存 MiB | 25.41 | 21.41 |
| 在线 RSS MiB | 25.10 | 24.05 |
| 断开后 GC 存活堆 MiB | 1.08 | 1.08 |
| 断开后 RSS MiB | 18.46 | 17.84 |
| 文件描述符，启动 → 在线 → 断开 | 7 → 1,031 → 7 | 7 → 1,031 → 7 |
| 协程，启动 → 在线 → 断开 | 2 → 1,026 → 2 | 2 → 1,026 → 2 |

GB TCP 是单向媒体发送。等待对端断开时，原来的 io.Discard 会在阻塞的 Read 调用期间借用 8 KiB 缓冲。改为 512 B 缓冲后，每路在线连接的存活堆平均减少约 7.52 KiB。网关仍可丢弃入站数据、识别 FIN 或读错误并取消会话，没有增加定时器或协程。该专项绕过 SIP 事务层，使用每路 4 帧队列和合成 RTP 载荷，不启动解码器。数值包含测试接收端、Go 运行时与网关媒体端，也不计系统内核的套接字缓冲。现场 Windows、ARM 实机及真实平台的资源降幅待测。

~~~sh
go test -c -o /tmp/streambridge-gb.test ./internal/gb28181
GOMAXPROCS=2 /tmp/streambridge-gb.test -test.v \
  -test.run '^TestConcurrentTCPPlaybackResources$' -tcp-playback-peers=512
~~~

### TCP 等待 SIP ACK 的媒体预留

同日用同一主机和 Go 工具链交替执行改动前后各 5 个独立进程。每档建立 512 路待确认 TCP 点播，始终暂停在媒体拨号之前。预留占用共享 PS/AU 配额，未激活输入或请求关键帧，发布路径不遍历预留。收到 ACK 后原子转为活动订阅，同一名额不会被竞争者抢走。普通 UDP 保持即时首帧路径，私有 UDP 等 ACK，私有 TCP 等 ACK 与媒体连接成功后才建队列。换绑时先取得新分支名额，等待中的会话在新分支继续等待。在途 ACK、换绑、取消、ACK 超时和拨号失败均有回环或并发回归。

| 每会话队列配置 | 改动前待 ACK 时的增量存活堆 | 改动后待 ACK 时的增量存活堆 | 改动前 / 后运行时内存 |
| --- | ---: | ---: | ---: |
| 64 帧 | 4.75 MiB | 0.55 MiB | 16.66 / 12.59 MiB |
| 1,024 帧 | 60.79 MiB | 0.55 MiB | 72.73 / 12.60 MiB |

中位数来自两次 GC 后的样本。两档释放后存活堆约 0.52–0.54 MiB，整个测试保持 6 个文件描述符及 3 个协程。这里的 512 路通过媒体会话入口测量，未开启 SIP 事务定时器、TCP 连接或 FFmpeg。旧的大队列尚未写入数据，RSS 不会按逻辑堆的幅度变化，不能据此估算现场物理内存。活动队列仍按配置占用，最坏情况预算继续按已确认会话数计算。

本机 SIP 回环在等待 ACK 时热换滤镜分支，检查旧分支释放、新分支预留且未缓冲，以及相同 dialog 收到 ACK 后通过 TCP 送出两帧来自新分支的 RTP/PS。两帧的 NAL 载荷不同，序号和时间戳向前，BYE 后新分支归还名额。用 FFmpeg 4.4.2 和 8.0.1 各跑一轮解码回归，两轮各有 8 次 UDP/TCP 点播、480 张 H.264 画面与参照逐帧匹配，冻结均为 0/8。最长 ACK 到 IDR 分别为 1.881 和 1.883 秒，受测试源 50 帧 GOP 影响。最长相邻帧间隔分别为 46.77 和 45.57 毫秒。两轮均覆盖延迟 ACK、快速重开、H.265、G.711、B 帧重排序及慢端换绑。

~~~sh
GOMAXPROCS=2 /tmp/streambridge-gb.test -test.v \
  -test.run '^TestPendingTCPPlaybackResources$' -tcp-playback-peers=512
go test -race ./internal/gb28181 -run '^TestReloadMovesPendingTCPReservationOnWire$'
STREAMBRIDGE_TEST_PLAYBACK=1 go test -race -v ./internal/gb28181 \
  -run '(DecodedPlayback|TCPPartialProgramStreamRecovery|MediaWindowBlockedPeer|ReloadSwitchesHealthyDialog|OutputSessionTCP)'
~~~

## Standard 网关组合长测

独立进程运行 320×180、10 fps、1 秒 GOP 的 H.264 运动测试源，同时打开原画 RTSP、滤镜 RTSP 和同滤镜的 HTTP MJPEG 预览。每轮保持三条客户端连接约 120 秒，在原连接内切换两次场景。退出后空闲 60 秒，下一轮重新订阅。RTSP 路由有 10 秒释放宽限，测试源再等待 5 秒。每 5 秒采网关状态及直接 FFmpeg 子进程，CPU 以单核 100% 计。RTSP 像素解码客户端、Pillow 与测试源进程均未纳入网关数据。

最终一轮运行 30 分 26.86 秒，10/10 次资源回收。20 次在播切换后，滤镜 RTSP 和 MJPEG 都在 808–910 ms 内收到两张可辨识的新场景帧。最长间隔使用单调时钟与相邻 RGB 像素摘要计算。首帧时间从启动各客户端计，包含接收端起播缓冲。

| 接收路径 | 实际解码、内容更新帧数 | 各轮首帧范围 ms | 最长像素更新间隔 ms |
| --- | ---: | ---: | ---: |
| 原画 RTSP | 12,064 | 1,153–2,104 | 119 |
| 滤镜 RTSP | 12,008 | 1,152–2,101 | 481 |
| HTTP MJPEG | 4,826 | 152–1,102 | 609 |

16,834 张滤镜或预览帧的遮罩内部取样全部达标。240 个活动采样点同时观察到一个共享滤镜编码进程和一个 MJPEG 解码进程。10 轮均在退订后 15.07–20.11 秒的采样点确认释放，精度受 5 秒采样间隔限制。

| 进程及指标 | 冷启动 | 活动峰值 | 第十轮回收后 |
| --- | ---: | ---: | ---: |
| 网关 RSS MiB | 18.37 | 25.60 | 25.50 |
| 网关私有页 MiB | 3.24 | 8.70 | 8.43 |
| Go 当前堆 MiB | 0.94 | 2.68 | 1.68 |
| 上次 GC 存活堆 MiB | 尚未 GC | 1.64 | 1.25 |
| Go 运行时内存 MiB | 11.46 | 17.10 | 17.10 |
| FD / socket | 9 / 3 | 21 / 7 | 9 / 3 |
| 协程 / OS 线程 | 12 / 6 | 39 / 9 | 12 / 9 |
| 网关 CPU % | 暂无间隔 | 1.3 | 0.0 |
| FFmpeg 数量 | 0 | 2 | 0 |
| FFmpeg RSS / 私有页总和 MiB | 0 / 0 | 98.52 / 25.99 | 0 / 0 |
| FFmpeg CPU 总和 % | 0 | 3.78 | 0 |

网关活动 CPU 中位数 0.9%。第一次回收时 RSS 为 24.91 MiB，后九次空闲末点为 25.27–25.50 MiB。十轮空闲末点的最近一次 GC 存活堆为 1.10–1.25 MiB，FD、socket、协程均回到冷启动基线。最终 361 次 GC 累计暂停 78.75 ms。两个 FFmpeg 的私有页合计在退订后的一个采样点到达 34.95 MiB，随后退出。RSS 求和可能重复统计共享页。

早期一轮在从两个线程关闭测试客户端的 Python HTTP 响应时有 9 次清理异常。脚本改为由读取线程独占关闭。三轮 111.85 秒短测和上述最终长测均无此异常。

## 冷空闲、原画和拼接录像

| 模式 | 时长 | RSS 起点 / 10 分钟 / 终点 / 峰值 MiB | 私有页起点 / 10 分钟 / 终点 / 峰值 MiB | GC 与回收 |
| --- | --- | --- | --- | --- |
| 冷空闲，30 秒一次 | 1,800.09 s | 18.41 / 19.77 / 20.42 / 21.00 | 5.22 / 4.33 / 4.48 / 5.93 | 10 次 GC，累计暂停 1.60 ms，末次存活堆 0.96 MiB。 |
| 冷空闲，1 秒一次 | 1,800.01 s | 18.27 / 21.38 / 21.57 / 21.85 | 3.14 / 5.37 / 7.88 / 8.16 | 14 次 GC，累计暂停 6.68 ms，末次存活堆 0.96 MiB。 |

两次冷空闲都保持 9 FD、3 socket、12 协程，未启动输入、滤镜或 FFmpeg。1 Hz 样本的 CPU 中位数 0.10%、平均 0.155%、峰值 0.40%，启动至状态接口可用为 168 ms。1 Hz 终点私有页仍高于 10 分钟采样点，需要更长窗口判断是否进入平台期。

原画 RTSP 独立运行 307.75 秒、两轮订阅。2,412 帧内容均有变化，首帧 1,363–2,090 ms，最长间隔 110 ms。网关活动 CPU 中位数 0.25%、峰值 0.50%，RSS 峰值 24.70 MiB、末点 24.53 MiB，私有页峰值 7.70 MiB、末点 7.52 MiB。末次 GC 存活堆 1.18 MiB，FD/socket/协程回到 9/3/12。两个活动时段均未启动滤镜、预览或 FFmpeg。

同源拼接与虚拟通道录像运行 134.35 秒、两轮。拼接画格使用同一个 RTSP 输入的实时画面与延迟 1 秒的历史，原画同时直通。拼接 745 帧均变化，首帧 4,066–4,385 ms，最长间隔 209 ms，逐帧验证两个隐私遮罩。并行原画 790 帧均变化，最长 108 ms。经 YAML 文件监听热启停虚拟通道录像，事件文件各解码 59 和 60 帧，遮罩全部通过。每轮各保留 6 个文件、约 2.09 MiB，采样到的录像环形缓存峰值 204,457 字节。网关活动 CPU 中位数 1.2%、峰值 2.3%，RSS 峰值 25.63 MiB，两个 FFmpeg 合计 RSS／私有页／CPU 峰值分别为 105.97 MiB／30.79 MiB／5.32%。退订后分别在 20.12 和 20.09 秒的采样确认释放，末点 FD/socket/协程为 9/3/14，回到该模式的冷启动基线。

## 媒体分配微基准

同主机三轮取中位数。每次有界双目标 PS 复用处理 25 个视频 AU 和 50 个音频包。微基准范围为内存中的 PS、队列和扇出操作。

| 操作 | 每次用时 | 每次分配 |
| --- | ---: | ---: |
| H.264 + PCMA，有界双目标 PS | 54.913 µs | 0 B，0 次 |
| HEVC + PCMU，有界双目标 PS | 47.931 µs | 0 B，0 次 |
| 128 KiB PS 回放复用缓冲 | 4.072 µs | 0 B，0 次 |
| 128 KiB PS 回放独占缓冲 | 16.155 µs | 139,504 B，3 次 |
| 128 KiB PS 解析基准 | 3.338 µs | 0 B，0 次 |
| 同帧扇出 100 目标 | 6.893 µs | 0 B，0 次 |

## 双版本回收短测

2027-01-02，Linux amd64、Go 1.27.5、Standard、GOMAXPROCS 2。本机合成 320×180、10 fps H.264，原画 RTSP、同源滤镜 RTSP 和 HTTP MJPEG 并行。两版各订阅两轮，每轮在播 16 秒、退订 28 秒，分别热切两次。三路逐帧检查变化，后两路共 942 张均通过遮罩像素检查。回收时间是约每 5 秒采样首次观测到全部释放的时间。

| FFmpeg | 变化帧数，原画 / 滤镜 / MJPEG | 最长间隔 ms，按同序 | 第一次 / 第二次回收 s | 网关 RSS 采样峰值 MiB | 两个 FFmpeg 子进程合计 RSS 采样峰值 MiB |
| --- | --- | --- | --- | ---: | ---: |
| 4.4.2 | 333 / 332 / 137 | 104 / 464 / 602 | 15.03 / 20.03 | 33.34 | 98.61 |
| 8.0.1 | 332 / 331 / 142 | 102 / 438 / 503 | 20.03 / 20.03 | 33.38 | 111.26 |

两组 FD / 套接字 / 协程从 9 / 3 / 12 到峰值 21 / 7 / 39，冷却后回到 9 / 3 / 12。两轮回收时上次 GC 存活堆分别为 5.80→5.83 MiB 和 5.83→5.50 MiB。这里的峰值为短测采样，较长时间的内存趋势见下节。

接收端退出时仍会输出末尾的 RGB 帧。原脚本先停止读管道，FFmpeg 8.0.1 在写管道时阻塞至 8 秒强制终止。修复后各自的读取线程停止计数，继续排空到 EOF，再关闭管道，强制终止仍判失败。CI 使用 Ubuntu 的 `python3-pil` 和同一个系统解释器。手工复测先选好 FFmpeg、FFprobe 和已构建的 Standard 网关。

~~~bash
/usr/bin/python3 -c 'from PIL import Image'
/usr/bin/python3 scripts/resource-soak.py "$gateway" --cycles 2 --active 16 --idle 28
~~~

## 资源采样与回收复测

Linux amd64 同主机使用 Go 1.27.5、两个逻辑 CPU、GOMAXPROCS 2。网关 SHA-256 为 `c42cc07289b648a5ae8edd32f729dfd9d3e671a9ebd27e7f80d9bdfd56e56039`，脚本 SHA-256 为 `697bb337bf82ad419252ddd2fcd824ba486d252a2f5b53abcce5aaef734c7d21`。该二进制含进程峰值与 Go 堆页采样及关闭点播后的时间线复用。后续状态窗口环形槽与虚拟通道快照修复另做专项回归。

| 冷空闲 30 分钟，1 Hz | 冷启动 | 10 分钟 | 30 分钟 | 采样峰值 |
| --- | ---: | ---: | ---: | ---: |
| RSS MiB | 18.85 | 21.81 | 21.91 | 23.00 |
| 私有驻留页 MiB | 3.24 | 5.45 | 5.55 | 6.63 |
| Go 当前堆 MiB | 0.93 | 0.97 | 1.83 | 1.95 |
| 上次 GC 存活堆 MiB | 尚未 GC | 0.97 | 0.97 | 0.98 |
| Go 运行时内存 MiB | 11.46 | 16.85 | 16.85 | 16.85 |
| Go 保留量估算 MiB | 6.74 | 8.63 | 8.73 | 10.16 |

启动至状态可读 173 ms。1,802 个状态样本，CPU 平均 0.146%，中位数 0.10%，峰值 0.40%。后 20 分钟 RSS 在 21.81–22.06 MiB、私有页在 5.45–5.70 MiB。任意 60 秒窗口内，RSS 与私有页的最大增量分别为 1.80 和 1.37 MiB。第 30 分钟 RSS 比初次样本高 16%，私有驻留页高 72%，后者超出冷基线上方 25% 的起始预算。14 次 GC 累计暂停 2.58 ms，FD、socket、协程保持 9/3/12，线程由 6 增至 8，无 FFmpeg。

320×180、10 fps 的原画、同源滤镜 RTSP 与兼容 MJPEG 并行运行 1,850.84 秒。每轮订阅 120 秒、退订后空闲 60 秒。20 次在播切换均在 904–914 ms 收到两张新场景画面。

| 接收路径 | 实际解码且内容变化帧数 | 各轮首帧范围 ms | 最长画面更新间隔 ms |
| --- | ---: | ---: | ---: |
| 原画 RTSP | 12,060 | 1,251–2,098 | 111 |
| 滤镜 RTSP | 12,000 | 1,248–2,100 | 479 |
| HTTP MJPEG | 4,820 | 249–1,109 | 610 |

16,820 张滤镜与预览画面均通过遮罩哨点检查。240 个活动样本均只有一个共享滤镜编码器和一个 MJPEG 解码器。10/10 轮在退订后 20.03–20.04 秒的采样点确认回收，到各轮空闲末点均为 9 FD、3 socket、12 协程和 0 FFmpeg。采样间隔为 5 秒。两子进程合计 RSS／私有页／CPU 峰值分别为 98.62 MiB／35.32 MiB／3.39%。网关活动 CPU 的中位数为 0.90%，峰值为 1.20%。

| 网关进程 | 冷启动 | 测试峰值 | 首轮回收后 | 第十轮回收后 |
| --- | ---: | ---: | ---: | ---: |
| RSS MiB | 18.79 | 26.09 | 25.42 | 25.85 |
| 私有驻留页 MiB | 3.67 | 10.72 | 8.48 | 10.72 |
| Go 当前堆 MiB | 0.95 | 2.68 | 1.98 | 2.11 |
| 上次 GC 存活堆 MiB | 尚未 GC | 1.61 | 1.22 | 1.24 |
| Go 运行时内存 MiB | 7.46 | 13.35 | 13.10 | 13.35 |
| Go 保留量估算 MiB | 6.76 | 11.46 | 10.96 | 11.20 |
| FD / socket / 协程 | 9 / 3 / 12 | 21 / 7 / 39 | 9 / 3 / 12 | 9 / 3 / 12 |
| OS 线程 | 7 | 9 | 8 | 9 |

前九轮空闲末点私有页在 8.01–8.60 MiB，第十轮退订后升到 10.72 MiB 并保持至测试结束。最终 RSS、GC 存活堆和连接计数处于前九轮空闲末点范围，台阶归因见下节。十轮空闲末点 RSS 在 25.42–25.85 MiB，GC 存活堆在 1.10–1.24 MiB。359 次 GC 共暂停 78.22 ms。结果仅覆盖本机 10 fps 无音轨合成输入及这段观察窗。

同一网关经 psutil 独立采样复跑两轮共 84.86 秒，两个 FFmpeg 均退出，最终两个采样路径均读到约 25.14 MiB RSS、7.46 MiB 私有页。另一版二进制带拼接及录像复跑两轮 138.26 秒，实时原画与延时拼接分别更新 680 和 635 帧，最长间隔 103 和 204 ms，两处遮罩均通过。每轮生成 6 个录像文件，事件文件解码 60 和 51 帧，末点 9 FD、3 socket、15 协程和 0 FFmpeg。两轮末点 RSS 24.36 → 24.77 MiB、私有页 7.25 → 10.09 MiB。相同模式需更长窗口证明回收后的私有页是否稳定。

### 状态速率采样分配

网关监控每秒采样。旧实现为前一个样本重建来源和 GB 目标索引，稳定拓扑也发生分配。采样现在直接比较位置和来源 ID 相同的来源行，目标行另核对运行代数。重排或热替换只在当次采样按需建立身份索引，该索引不进入历史或运行缓存。来源换代后从新的计数基线起步，跨来源移动的目标仍按运行代数衔接。

Linux amd64、Go 1.27.5、固定两个逻辑核、相同样本，每个规模四次 300 ms 微基准取中位数。下表只计状态增量计算。来源采集、现有历史存储和 JSON 编码另外执行。

| 来源数 × 每路 GB 目标数 | 旧耗时 | 新耗时 | 分配 B/op | 分配次数 |
| --- | ---: | ---: | ---: | ---: |
| 1 × 0 | 61.15 ns | 20.96 ns | 0 → 0 | 0 → 0 |
| 1 × 20 | 1.916 µs | 0.226 µs | 3,528 → 0 | 5 → 0 |
| 16 × 8 | 13.63 µs | 1.63 µs | 37,328 → 0 | 14 → 0 |
| 128 × 16 | 261.44 µs | 29.86 µs | 600,320 → 0 | 32 → 0 |

Standard 定向 race 五轮、Lite 和 Lite-Web 各两轮通过，覆盖来源和目标重排、换代、并发点播诊断、资源指标和历史不可变性。本机 98.84 秒组合回环测试通过，原画、滤镜、MJPEG 分别变化 492、480、196 帧，最长间隔 105、436、603 ms，676 张处理帧全部通过遮罩检查。两个循环均约在第 20 秒采样点确认媒体资源释放。另以合成 H.264 1280×960、25 fps 和 G.711 A-law 进行 8 通 GB 回环点播，480 帧与原像素匹配，最长 ACK 至 IDR 为 1,883 ms，最大到帧间隔 41.63 ms，冻结 0/8。当前测试未测这项优化的长期 RSS 收益，且属于本机源码阶段。

### Linux 私有驻留页归因

对照旧长测的两段单调时间线及各自文件结束时间，私有页从 8.60 跳到 10.72 MiB 的首个样本位于并行冷空闲实例退出后约 0.85 秒。两次样本的 RSS 同为 25.85 MiB，GC 存活堆同为 1.24 MiB，归还页同为 2.15 MiB。

本机对照固定一个观察进程，另起和结束使用同一可执行文件的实例。观察进程可执行文件的只读映射 RSS 始终为 14,680 KiB。同文件实例运行时这些页全部计入 Shared_Clean。它退出后，2,624 KiB 转入 Private_Clean，Shared_Clean 同量下降。该秒的 Go 匿名堆仅变化 4 KiB。使用相同字节、不同 inode 的副本运行和退出时，无对应映射变化。每段只保留映射类别与数值，避免在样本中保留映射路径。

Linux 网关诊断复用已有 smaps_rollup，分别报告 RSS、私有驻留页和匿名 RSS（API 字段 anonymous_rss_mib）。内核报告不可读时由 statm 提供 RSS。采样保持按需和一秒缓存，未引入周期 GC 或内存回收任务。Linux 资源与描述符用例 Standard 五轮、Lite-Web 三轮 race 通过。Windows amd64、Linux ARMv7 测试二进制交叉编译通过。同机同核对照四轮，资源刷新中位数从 139.10 µs、680 B/op、21 allocs/op 降至 129.12 µs、599 B/op、19 allocs/op。缓存约 42 ns、零分配。私有页包含进程独占的文件映射，匿名 RSS 包含 Go 堆、运行时元数据与其他匿名映射。判断驻留开销变化时同时看两项和 GC 存活堆。Windows Working Set、Private Bytes 和私有工作集按各自的系统定义采样。

### 空闲采样频率与自然回收

相同二进制的不同 inode 分别运行 15 分钟冷空闲。每组 9 FD、3 socket、12 协程、零 FFmpeg，网关匿名 RSS 的差异随完整状态轮询频率增加。1 Hz 组 CPU 平均为单核的 0.16%，触发 7 次 GC，末次存活堆 0.94 MiB。

| 完整状态请求 | 样本数 | RSS 起点 → 末点 MiB | 匿名 RSS 起点 → 末点 MiB | 私有驻留页起点 → 末点 MiB | Go 归还页末点 MiB |
| --- | ---: | ---: | ---: | ---: | ---: |
| 起、止请求，无中间轮询 | 3 | 18.96 → 20.20 | 3.25 → 4.23 | 5.63 → 6.80 | 3.65 |
| 30 秒一次 | 32 | 18.99 → 20.45 | 3.27 → 4.48 | 5.65 → 7.05 | 3.48 |
| 1 Hz | 902 | 18.98 → 21.94 | 3.27 → 5.42 | 5.64 → 7.98 | 4.09 |

临界预算仍按相同采样频率评估。1 Hz 的匿名 RSS 从冷启动到 15 分钟增加 66%，为常驻与诊断路径各留出优化空间。以上为本机单次对照。

同为 1 Hz 的八分钟复核各发出 482 次请求。复用一个 HTTP 连接时匿名 RSS 末点为 5.08 MiB，每次新连时为 5.30 MiB。对应峰值为 6.32 和 5.57 MiB。两者都出现空闲驻留增量，连接复用对照排除了新建连接是唯一来源。

另以相同匿名指标版运行两轮组合订阅，每轮播出 60 秒，随后冷却 10 分钟。两轮分别在第 20.04 秒和第 20.03 秒的采样点确认回收，FD/socket/协程为 9/3/12，FFmpeg 为 0。此后自然 GC 与 Go 归还页继续变化。

| 退订后 | 首轮匿名 RSS / 已归还页 MiB | 第二轮匿名 RSS / 已归还页 MiB |
| --- | ---: | ---: |
| 60 秒 | 7.66 / 6.13 | 7.75 / 6.11 |
| 180 秒 | 6.38 / 7.44 | 5.95 / 7.92 |
| 300 秒 | 5.22 / 8.63 | 5.29 / 8.61 |
| 600 秒 | 5.22 / 8.63 | 5.29 / 8.61 |

600 秒末点，两轮 RSS 为 22.99/23.07 MiB，私有驻留页为 8.28/8.23 MiB，GC 存活堆为 1.02/1.02 MiB，Go 运行时总内存为 17.10/17.10 MiB。实际归还页增加约 2.5 MiB，匿名 RSS 同量级下降。60 秒轮次便于发现残留连接，确认完整内存回落还需数分钟。对照未主动触发 GC，媒体期间各路正常出帧，最长间隔为原画 109 ms、滤镜 478 ms、MJPEG 613 ms。

### 一小时冷空闲与二十轮组合复测

两组使用 Linux 6.8.0-149、Go 1.27.5、GOMAXPROCS 2，各固定两个不同逻辑核。开测时从共享源码树构建，网关 SHA-256 为 6b0640593028ef63ce3988e31e825db81425880753a1fda18324fd891150320a，脚本 SHA-256 为 f869d4be7f5137544ab7254fd72526e6ca2e9c28c1c91a68c4bfb8bbdf03ef0c。两组固定二进制早于匿名 RSS API，另从目标进程的 smaps 独立采集。15 分钟频率对照和延长冷却使用含匿名 RSS 的网关 101921579d6bf9202c529681d60c1774c3f25ce7063a74bd852edb2ddb7b188c。

| 1 Hz 冷空闲 | 冷启动 | 10 分钟 | 30 分钟 | 60 分钟 | 采样峰值 |
| --- | ---: | ---: | ---: | ---: | ---: |
| RSS MiB | 18.93 | 21.85 | 22.04 | 22.23 | 22.60 |
| 私有驻留页 MiB | 3.25 | 5.41 | 5.48 | 5.67 | 6.23 |
| Go 当前堆 MiB | 0.95 | 0.94 | 1.76 | 1.76 | 1.98 |
| GC 存活堆 MiB | 尚未 GC | 0.94 | 0.95 | 0.96 | 0.96 |
| Go 归还页 MiB | 4.70 | 4.29 | 4.24 | 4.06 | 4.70 |
| Go 保留量估算 MiB | 6.76 | 8.56 | 8.61 | 8.79 | 10.00 |

冷空闲 3,600.01 秒，3,602 个状态样本。启动至可读 167 ms，CPU 平均单核 0.16%，峰值 0.60%，29 次 GC 累计暂停 6.71 ms，FD/socket/协程全程 9/3/12、FFmpeg 为 0。末点相对冷启动 RSS 增 17%，私有驻留页增 75%，后者未过 25% 起始预算。从第 10 分钟到第 60 分钟，RSS 为 21.85–22.23 MiB、私有驻留页 5.41–5.67 MiB、GC 存活堆 0.94–0.96 MiB。

组合 3,670.82 秒。原画 RTSP、滤镜 RTSP、MJPEG 共解码 24,120／24,000／9,640 张变化帧，首帧范围 1,241–2,106／1,238–2,102／239–1,103 ms，最长画面更新间隔 110／482／617 ms。33,640 张滤镜和预览帧均通过遮罩哨点，40 次在播切换后收到两张新画面耗时 904–914 ms。20/20 轮均约在第 10 秒的采样点确认无 FFmpeg，在第 15 秒的采样点回到 9 FD、3 socket、12 协程，在第 20 秒的采样点确认输入空闲，采样间隔 5 秒。活动网关 CPU 中位数 0.90%、峰值 1.40%。两个 FFmpeg 的合计采样峰值分别为 RSS 98.86 MiB、私有页 35.32 MiB、CPU 3.60%。

| 每轮 60 秒冷却末点 | RSS MiB | 私有驻留页 MiB | Go 当前堆 MiB | GC 存活堆 MiB | Go 归还页 MiB |
| ---: | ---: | ---: | ---: | ---: | ---: |
| 1 | 25.53 | 8.21 | 1.80 | 1.18 | 6.30 |
| 2 | 25.50 | 8.18 | 1.05 | 1.05 | 6.42 |
| 3 | 25.71 | 8.33 | 2.02 | 1.19 | 6.30 |
| 4 | 25.62 | 8.18 | 1.53 | 1.19 | 6.38 |
| 5 | 25.60 | 8.16 | 1.56 | 1.20 | 6.42 |
| 6 | 25.67 | 8.23 | 1.84 | 1.21 | 6.36 |
| 7 | 25.87 | 8.43 | 2.22 | 1.21 | 6.17 |
| 8 | 25.73 | 8.29 | 2.29 | 1.20 | 6.33 |
| 9 | 25.90 | 8.46 | 2.39 | 1.21 | 6.17 |
| 10 | 25.91 | 8.47 | 2.28 | 1.20 | 6.17 |
| 11 | 25.80 | 8.36 | 2.12 | 1.20 | 6.29 |
| 12 | 25.93 | 8.49 | 1.90 | 1.20 | 6.16 |
| 13 | 25.93 | 8.49 | 1.79 | 1.20 | 6.16 |
| 14 | 25.94 | 8.50 | 2.19 | 1.20 | 6.16 |
| 15 | 26.04 | 8.60 | 1.14 | 1.10 | 6.05 |
| 16 | 25.89 | 8.45 | 1.90 | 1.21 | 6.20 |
| 17 | 25.93 | 8.49 | 2.31 | 1.20 | 6.15 |
| 18 | 25.94 | 8.50 | 1.10 | 1.08 | 6.11 |
| 19 | 25.94 | 8.50 | 2.24 | 1.21 | 6.17 |
| 20 | 25.81 | 11.04 | 1.13 | 1.09 | 6.30 |

第 20 轮正在播出时，同一二进制的冷空闲组退出。前后 smaps 样本的 RSS 均为 26,564 KiB，匿名内存均为 8,128 KiB，Go 匿名堆均为 5,500 KiB。可执行文件的只读映射共 16,780 KiB，其中 Shared_Clean 减 2,736 KiB，Private_Clean 同量增加。网关 5 秒采样的组合私有页因此一度达到 11.20 MiB。此前 19 轮私有驻留页为 8.16–8.60 MiB，GC 存活堆从第一轮 1.18 MiB 到第十九轮 1.21 MiB。第 20 轮末点 GC 存活堆回到 1.09 MiB。证据覆盖本机合成媒体、小分辨率和此观察窗。要单独比较私有页冷启动预算，串行执行长测或为进程使用不同 inode，并附匿名 RSS 与录制的映射类别。

## 解码与弱网交叉验证

| 路径 | 本机复测证据 |
| --- | --- |
| 真实节奏 H.264 与 G.711 A-law 点播 | 1280×960、25 fps、50 帧 GOP，UDP/TCP 混合 8 通。含延迟 ACK、重传响应、GOP 中途入会和快速重开。480 帧与输入像素逐帧匹配，0/8 通冻结，ACK 至完整 IDR 最长 1,881 ms，最长收帧间隔 41.45 ms。 |
| RTSP → GB 原画与转码 | 5 项 H.264/H.265、G.711 A/μ 和 B 帧用例通过。其中 HEVC Main 含两个 B 帧的用例跨中途入会验证 26 个按显示顺序排列的匹配帧。 |
| RTSP 音视频恢复 | 7 项测试覆盖仅 G.711 丢包、视频 SSRC 和序号断点、扩展时戳、B 帧时序、长初始 GOP、音频持续时视频断流重连，以及不同分辨率的主备回切与解码。 |
| TCP 弱网与慢端 | 六项背压测试各三轮通过。真实回环 socket 接收端暂停读取，窗口归零，2,118,124 字节关键帧批次写出 65,044 字节后约 5 秒超时，记录重传 162,610 字节。另测健康会话保留、队列超龄、慢端隔离。 |
| 4K HEVC Main10 与 B 帧 | 本机 25 fps、14.01 Mbit/s、最大 AU 174 KiB，720p H.264 输出 98/100 帧及 195/200 G.711 包。首帧 125.87 ms，最长间隔 62.25 ms，最大音画时间差 40 ms。输入后只保留 100 ms 接收尾窗。 |
| 4K H.264 高码率 | 25 fps、56.55 Mbit/s、最大 AU 391 KiB，720p 输出 100/100 帧及 199/200 G.711 包。首帧 72.45 ms，最长间隔 51.08 ms，最大音画时间差 40 ms。 |
| 场景插播音轨 | `TestSceneAudioPlayback` 与 `TestSceneLoopCancellationAndRecovery` 各三轮 race。39 个组合、2,286 个视频帧，活动音画差最大 70 ms，音频间隔最大 25 ms。21 个循环子项各只起一个编码进程，画面最长间隔 63 ms。 |
| 拼接音轨与历史画面 | `TestLiveMixedGrid` 等四项拼接音频用例及 `TestDelayedCompositePlaysEarlierPicturesOnSharedTimeline` 等四项拼接/历史用例各三轮 race。延迟画面按共同时间线逐帧匹配 14 张，验证同源复用与遮罩继承。 |
| 录像与缓存 | 录像限额、事件前后缓存、过载、历史数据所有权与空闲释放的定向 race 连续十轮通过。 |
| Chrome 真实网关 | `TestDirectorBrowserAgainstLiveGateway` 53.79 秒通过。主预览绘制 111 帧、最长间隔 1,019 ms。主动结束解码器后重新发起请求 267 ms，恢复窗口最长绘制间隔 1,101 ms。6 个浏览器请求均关闭，后端处理器为 0。并行滤镜 RTSP 420 个不同访问单元，最长间隔 983 ms。 |

组合长测使用 10 fps、无音轨 H.264，动态切换的是固定颜色场景。带音轨、4K、B 帧、弱网和浏览器数据来自独立短测。录像、拼接来自两轮短测。多路 4K、低帧率长 GOP、丢包重连或注册续期连续 30 分钟的资源趋势，以及 GB 平台到实际浏览器的链路仍未长测。现场 Windows Working Set / Private Bytes、ARM/ARMv7、macOS、真实接收端、其他浏览器、功耗和温升仍需独立样本。PS 声明复用速率与 4K 双目标直通的较早验证见 [架构与性能](architecture.md#020-dev-本地流畅度与资源实测)。

## GB 视频插播与素材时序

`TestGBFiniteVideoInsertionKeepsDecodableTCPDialog` 使用 320×180、25 fps 模拟摄像机和含 B 帧的合成短片。接收端通过 SIP 建立一条 TCP 点播，重组 RTP/PS 后实际解码。FFmpeg 4.4.2 和 8.0.1 的本机 race 复测均收到 14 帧摄像机、40 帧插播、24 帧恢复画面。素材亮度按显示顺序增长，逐帧遮罩有效，三段内最大到帧间隔约 41–44 ms，最后一帧素材到首帧恢复约 39–41 ms。插播开始后跨 EOF 的 G.711 RTP 间隔最大 20 ms，实测整条链路最大音频间隔 480–500 ms，发生在切入阶段。测试同时核对视频 RTP 时间递增、序号连续、SSRC、ACK、一次 RTSP PLAY 和 BYE 后的连接、订阅、编码器回收。

有限素材此前在自然 EOF 后可能再起一次编码器。重启会等待摄像机关键帧，画面可以已恢复一次又停顿。当前当次激活已完成、其余图层和恢复音轨相同，复用插播编码器渲染基线画面。图层或输出音轨实质变化仍走关键帧切换；循环主动取消同样走切换。短片回归检查自然结束时 PID 保持、启动计数不增，以及重新订阅不会把已结束的激活再次播放。

`TestSceneVideoTrackTiming` 使用 160×96 合成 VFR 素材，首图 PTS 为 5 秒，帧间交替 50/150 ms，视频有效时长 1.10 秒。四种组合为短音轨循环、长音轨循环、长音轨一次播完、带 90° 显示矩阵的循环。FFmpeg 4.4.2 与 8.0.1 每组均收 59 帧输出，插播显示相位按独立解码的参考像素比较。素材内容最长保持 160 ms，网关出帧的最长墙钟间隔分别为 71 与 80 ms，音频包间隔 20 ms，该测试按最近已读视频 PTS 计算的音画差最大 40 ms。短音轨补静音，长音轨按视频端点结束，一次播放恢复摄像机音色。该组测滤镜输出访问单元，TCP GB 的到达间隔另见下表。

### 720p 与 1080p 本机 GB TCP 短测

`TestGBSyntheticVideoInsertion` 在测试临时目录生成 1280×720、25 fps、9.12 秒的 H.264 High / YUV420P 与 AAC 正弦音轨 MP4。码率目标 4 Mbit/s，上限 6 Mbit/s，固定 100 帧 GOP，关闭场景切分，每两帧 B 帧后跟参考帧。ffprobe 独立验得 228 帧、150 帧为 B 帧。固定素材分别插到 720p、1080p 的 25 fps H.264 模拟摄像机上，尺寸同名即摄像机及输出尺寸，滤镜编码配置 5 Mbit/s，音频为模拟 G.711 A-law。单次用素材音轨，循环用素材和摄像机混音，两轮回卷后主动取消。合成编解码数据可离线复跑。另用本地素材做过相同矩阵，样本 AAC 为静音，故其音频结果仅用于核对音轨切换和包连续性。合成的音色和相位核对见 `TestSceneAudioPlayback`、`TestSceneVideoTrackTiming`。

Linux amd64、Go 1.27.5 软件转码，CPU 亲和性同时限制 Go 测试进程和 FFmpeg 子进程。每行取各组合实测范围或最大值，单位 MiB 的 RSS 为活跃滤镜 FFmpeg 一秒采样峰值。

| 素材 / FFmpeg / 逻辑核 | 组合 | 插播帧率（fps） | 插播内最长到帧 | 自然 EOF 转回 | 循环取消转回 | 滤镜 FFmpeg RSS |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| 合成 / 4.4.2 / 2 | 4 | 25.22–25.36 | 59 ms | 78–82 ms | 401–523 ms | 88.72–117.70 |
| 合成 / 8.0.1 / 2 | 4 | 25.23–25.41 | 131 ms | 80–83 ms | 372–407 ms | 129.09–221.77 |
| 合成 / 8.0.1 / 1，1080p | 2 | 25.37–25.42 | 74 ms | 76 ms | 400 ms | 191.91–203.09 |
| 本地素材 / 4.4.2 / 亲和性未单列 | 4 | 25.26–25.49 | 111 ms | 83–86 ms | — | 101–131 |
| 本地素材 / 8.0.1 / 2 | 4 | 25.28–25.53 | 69 ms | 72–91 ms | 342–357 ms | 157–228 |
| 本地素材 / 8.0.1 / 1，1080p | 2 | 25.35–25.56 | 93 ms | 66 ms | 351 ms | 212–218 |

合成组每个单次实际解码 228 帧，循环解码 492–495 帧。滤镜报告的主动跳帧和输入队列溢出均为零，队列峰值 4–11 帧。插播时音频 RTP 间隔 20 ms、视频 PTS 间隔 40 ms，最邻近的音视频 RTP 时间戳在本组样本相等。两种编码流的时钟对齐与声画内容同步应分别测量。自然 EOF 转回以末帧素材到首帧摄像机的接收时间计算；取消以发出操作到首帧摄像机计算。一秒采样的进程 RSS 仅含活跃滤镜编码器，未覆盖转场时的短命预处理子进程、Go 网关、接收端解码器或浏览器。CPU 为采样间隔的单逻辑核百分比，不能当作瞬时最大值。以上单核合成 FFmpeg 8.0.1 的 CPU 采样峰值为 40.4–45.2%，最新画面在网关的处理延迟样本峰值为 168–296 ms；峰值反映各自在同机短测的样本。Linux 上曾在 FFmpeg 4.4.2 自然结束后看到已解除目录链接的私有暂存文件仍由活跃进程持有，编码器退出后 FD 释放。Windows 文件在用时的清理行为仍待验证。

浏览器兼容 MJPEG 预览常规最多 8 fps，紧凑模式最多 4 fps。此处帧率来自 GB 接收端解码，浏览器路径、现场接收端和硬件解码均另行验收。不同 FFmpeg 构建的进程工作集差异明显，设备容量评估应使用部署机上的同版构建、相同源和输出规格。

### 离线复测与 CI

[CI 工作流](../.github/workflows/ci.yml) 在 push 和 pull request 上运行。Ubuntu Standard job 安装 FFmpeg，随后执行全仓普通测试和 race，覆盖短片的 GB TCP 及素材时序。两项媒体用例位于 Standard 文件，Lite、Lite-Web 与 Windows 的选定用例 job 不执行。短片会在缺少 FFmpeg 或 ffprobe 时跳过，未列入该工作流显式禁止跳过的 29 项视觉测试清单。长素材矩阵和本地素材入口都需手动设置环境变量，CI 没有启用它们。

本机需要一对匹配的 FFmpeg 和 ffprobe，FFmpeg 含 libx264、AAC 和 lavfi。将要测的版本加入 PATH 后执行。下面的按需合成矩阵只生成临时文件，不读取原片或访问外部网络。可先生成 Go 测试二进制再限制 CPU，避免把编译时间和 CPU 算到媒体测量里。CPU 编号应换成本机可用编号。

~~~sh
go test -race -count=1 -v -run '^Test(GBFiniteVideoInsertionKeepsDecodableTCPDialog|SceneVideoTrackTiming|VideoMetadataTrackTiming|CompletedVideoContinuationRequiresSameProtectedOutput|CompletedVideoIdleAndReopen)$' ./internal/app ./internal/filter ./internal/assets
work=$(mktemp -d)
go test -c -o "$work/insertion.test" ./internal/app
STREAMBRIDGE_TEST_SYNTHETIC_VIDEO=1 GOMAXPROCS=2 taskset -c 0,1 "$work/insertion.test" -test.v -test.timeout=4m -test.run '^TestGBSyntheticVideoInsertion$'
STREAMBRIDGE_TEST_SYNTHETIC_VIDEO=1 GOMAXPROCS=1 taskset -c 0 "$work/insertion.test" -test.v -test.timeout=3m -test.run '^TestGBSyntheticVideoInsertion$/^1080p$'
~~~

本地 MP4 复测可通过受控进程环境中的 `STREAMBRIDGE_TEST_VIDEO` 运行 `TestGBLocalVideoInsertion`。该入口适合 1–25 秒、含音轨且有持续画面变化的素材，仅在本机临时复制。原片及其路径不得进入仓库或共享测试日志。

## 复测方法

需要 Linux procfs、FFmpeg、Python 3.10+ 和 Pillow。以下 CPU 编号应换成当前主机可用编号。将输出写到同一临时目录，采样 JSONL 可直接使用 `jq` 或 Python 读取。

~~~sh
soak_dir=$(mktemp -d)
go test -c -o "$soak_dir/gb.test" ./internal/gb28181
go build -o "$soak_dir/streambridge" ./cmd/gateway
GOMAXPROCS=2 taskset -c 13,14 "$soak_dir/gb.test" -test.v \
  -test.run '^TestRepeatedPlayback$' -test.timeout=40m -playback-soak=35m > "$soak_dir/gb.log"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cycles 10 --active 120 --idle 60 > "$soak_dir/combined.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cold-idle 1800 --cold-sample 30 --cycles 0 > "$soak_dir/cold-idle.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cold-idle 1800 --cold-sample 1 --cycles 0 > "$soak_dir/idle-1hz.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cold-idle 3600 --cold-sample 1 --cycles 0 > "$soak_dir/idle-60m.jsonl"
taskset -c 13,14 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cycles 20 --active 120 --idle 60 --cold-idle 30 --cold-sample 5 > "$soak_dir/combined-60m.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --cycles 2 --active 60 --idle 600 --cold-idle 10 --cold-sample 5 > "$soak_dir/long-cooldown.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --raw-only --cycles 2 --active 120 --idle 30 > "$soak_dir/raw.jsonl"
taskset -c 11,12 python3 scripts/resource-soak.py "$soak_dir/streambridge" \
  --pip-recording --cycles 2 --active 36 --idle 24 > "$soak_dir/pip-recording.jsonl"
go test -race ./internal/filter -run '^Test(SceneAudioPlayback|SceneLoopCancellationAndRecovery)$' -count=3 -v
go test ./internal/media -run '^$' -bench 'Benchmark(FanoutPublish100Targets|ProgramMuxerBoundedFanout|PSReplayWrite)$' -benchmem -count=3
STREAMBRIDGE_TEST_PLAYBACK=1 go test ./internal/gb28181 -run '^TestDecodedPlayback$' -count=1 -v
STREAMBRIDGE_TEST_4K=1 go test ./internal/filter -run '^Test(Main10Live|H264Live4K)$' -count=1 -v
~~~

本机原始记录位于私有目录 `/tmp/sb-soak-1bsw39ba`。`gb.log`、`final-combined.log`、`cold-idle.log`、`idle-1hz.log`、`raw-only.log`、`pip-recording.log` 和 `media-bench.log` 分别对应长测、专项采样和微基准。组合复跑所用脚本 SHA-256 为 `dc36fa94bcbd5061de8efe867388332134c596edfd57744ece1bbd071fd1c07f`，之后的脚本在 JSONL 的 `start` 记录中包含脚本和二进制摘要。采样只记录本机合成源和数值状态。

在 Windows PowerShell 从仓库根目录复测，使用独立的本机 Standard 测试二进制和可在 `PATH` 上调用的 FFmpeg。前台控制台用于向测试子进程组发出 CTRL_BREAK；为每次测试创建独立的临时配置和素材目录，所有监听仅在 127.0.0.1。脚本自动开启 psutil 采样并另行记录网关 API 数据。采样只输出状态数值，测试实例的随机令牌留在受控临时文件、回环请求和对应测试进程内。

~~~powershell
py -m pip install pillow psutil
if ($LASTEXITCODE -ne 0) { throw 'Installing soak dependencies failed' }
$SoakDir = Join-Path ([System.IO.Path]::GetTempPath()) ('streambridge-soak-' + [guid]::NewGuid())
New-Item -ItemType Directory -Path $SoakDir | Out-Null
$Gateway = Join-Path $SoakDir 'streambridge.exe'
go build -o $Gateway ./cmd/gateway
if ($LASTEXITCODE -ne 0) { throw 'Building the soak gateway failed' }

function Invoke-StreamBridgeSoak {
    param([string]$LogName, [string[]]$Options)
    $LogPath = Join-Path $SoakDir $LogName
    py -u scripts/resource-soak.py $Gateway @Options | Set-Content -Encoding ASCII -Path $LogPath
    if ($LASTEXITCODE -ne 0) { throw "StreamBridge soak failed. See $LogPath" }
    $Final = Get-Content -LiteralPath $LogPath -Tail 1 | ConvertFrom-Json
    if ($Final.event -ne 'pass') { throw "StreamBridge soak did not finish. See $LogPath" }
}

Invoke-StreamBridgeSoak -LogName 'cold.jsonl' -Options @('--cold-idle', '3600', '--cold-sample', '1', '--cycles', '0')
Invoke-StreamBridgeSoak -LogName 'combined.jsonl' -Options @('--cold-idle', '30', '--cold-sample', '5', '--cycles', '20', '--active', '120', '--idle', '60')
Invoke-StreamBridgeSoak -LogName 'pip-recording.jsonl' -Options @('--pip-recording', '--cycles', '2', '--active', '36', '--idle', '24')
~~~

比较首个状态样本、最后十分钟空闲样本、各轮活动峰值和退订后基线。Windows 独立采样 Working Set、Private Bytes、线程、句柄和各 FFmpeg 子进程，同网关的 GC、堆、协程和 TCP/UDP 端点数按时间对应。脚本在全部测试进程正常退出且临时目录完成清理后才记 pass。Linux 原生和 psutil 采样各复跑两轮完成，psutil 与 API 在末次采样均报告 RSS 25.34 MiB、私有驻留页 10.56 MiB。Windows 进程清理和 Private Bytes 读数分别验证了模拟正常、超时与字段语义，实际 Windows 长测待运行。旧版现场样本见[版本验收记录](verification.md#v0934-dev--点播写入与资源采样)。

## PS 批量读取、音频与慢端恢复

2027-01-02，Linux amd64、i7-10700K、Go 1.27.5。以 `363e1ae` 加同一套基准作为对照，固定单核，每组各 3 个独立进程交替执行，每项计时 250 ms，列中位数。一个操作封装 25 个视频 AU 与 50 个 160 B 的 G.711 包并扇出到两个目标。同步组随发随读，批量组只有第二个目标积攒 5 帧视频与 10 个音频包再读，等价于 200 ms 媒体量。计时范围是内存中的复用与队列操作。

| 读取方式 | 每操作耗时，前 → 后 | B/op，前 → 后 | allocs/op，前 → 后 |
| --- | ---: | ---: | ---: |
| H.264 + PCMA，同步 | 56.779 → 59.248 µs | 55 → 55 | 0 → 0 |
| HEVC + PCMU，同步 | 51.330 → 50.970 µs | 23 → 24 | 0 → 0 |
| H.264 + PCMA，批量 | 99.635 → 61.722 µs | 248,261 → 14 | 108 → 0 |
| HEVC + PCMU，批量 | 85.990 → 55.281 µs | 133,570 → 6 | 108 → 0 |

批量组耗时分别下降 38% 和 36%。同步组 H.264 本轮增加 4.3%，HEVC 下降 0.7%。各进程包含首次申请缓冲的开销，allocs/op 按整数报告。所有来源按需共用 256 B 至 512 KiB 的 12 档空闲池，各档最多保留 16、16、8、8、8、8、8、4、4、2、2、1 块。`TestPSBufferBoundedAfterBurst` 验证逐档填满后的空闲载荷上限由 2,096,640 B 降至 1,970,176 B（1,924 KiB）。512 KiB 档少一个空闲槽，多路大帧重叠仍可临时分配。在途引用、元数据、队列和运行时另计。

- `TestOverBudgetG711PreservesQueuedPictures` 验证单包大于字节预算的 PCMA/PCMU 只计入音频丢弃。两条 PS 队列与 AU 队列保留各自待发画面，刷新分支后原有的视频恢复标记仍生效。
- `TestRTSPG711PayloadLifetime` 通过本机 TCP 和 UDP 假源延后读取 8 个不同包，包含填充和扩展头。gortsplib v5.7.1 为每个接收成功的交织帧分配独立缓冲，长度与容量相等且无扩展头的 G.711 载荷可直接只读共享。AU 订阅保留有额外容量的接收缓冲或扩展头时仍紧凑复制。升级依赖时需复核所有权。
- `TestPooledPSBlockedPeerDecodedRecovery` 用 FFmpeg 4.4.2 生成 320×240、25 fps、16 帧 GOP 的 H.264 + PCMA、HEVC + PCMU，分别用 360 和 600 KiB 填充跨过池上限，时间戳跨 PS 33 位和 RTP 32 位回绕。两端读取同一份 PS，队列预算 32 KiB、8 帧、200 ms。慢端阻塞 320 ms，快端收到完整 32 帧和 64 个音频包，慢端收完在途首帧后从第二个 GOP 恢复，共 17 帧和 32 个音频包。三轮 race 逐包校验 RTP 序号、时间戳及载荷，逐帧解码核对快端全部画面与慢端恢复的 16 张画面。退出后订阅和队列清空。`net.Pipe` 配合虚拟时钟测得快慢端最长写出间隔分别为 40 和 320 ms，末包音频时间戳领先视频 20 ms。现场网络、接收端同步及长期 RSS 另验。

```sh
GOMAXPROCS=1 go test -run '^$' -bench '^BenchmarkProgramMuxer(Bounded|Burst)Fanout$' -benchmem -benchtime=250ms ./internal/media
GOMAXPROCS=2 go test -p 1 -race -count=3 -run '^Test(OverBudgetG711PreservesQueuedPictures|PSBuffer.*|RTSPG711PayloadLifetime|PooledPSBlockedPeerDecodedRecovery)$' ./internal/media ./internal/source ./internal/gb28181
```

## GB 热切后多目标时钟平移

2027-01-02，Linux amd64、i7-10700K、Go 1.27.5。GB 对话切到时间线较早的输入后，需要将新分支的 RTP 时间戳及 PS 的 SCR、PTS、DTS 一同向前平移。此前每条有偏移的输出都要复制整张 PS。超过 512 KiB 的关键帧绕过缓冲池，慢端会把私有副本持有到写入完成或失败。

现在发送前按 PS 包长跳过音视频载荷，先验证全帧头，再按发送顺序把时钟字段改写到已有 RTP 包或 TCP 批次内。共享 PS 保持只读，时钟游标只暂存一段最长 10 字节的字段。每次写完释放发送缓冲，不新增缓存档位、计时器、协程或空闲会话状态。零偏移沿用直接分包。原始大帧的首次复用封装、网络写入和接收端资源仍要独立预算。

对照 `6ba5914`，基准和采样测试代码一致，旧版用 Go overlay 恢复发送与时钟平移实现。新旧各五个独立进程，轮流先跑，表中为中位数。`BenchmarkSharedTCPFrame` 固定单核，每项 170 ms。每次操作让两个 TCP 会话发送同一份已经封装的 H.264 IDR，第二个会话按表中条件平移 90,090 个 90 kHz 刻度。计入会话检查、分包和批次写入内存接收器，排除 PS 封装及系统网络开销。

| NALU 大小 | 两路零偏移 µs/op，前 → 后 | 一路平移 µs/op，前 → 后 | 一路平移 B/op，前 → 后 | 一路平移 allocs/op，前 → 后 |
| --- | ---: | ---: | ---: | ---: |
| 16 KiB | 1.626 → 1.547 | 2.050 → 1.681 | 0 → 0 | 0 → 0 |
| 384 KiB | 27.385 → 27.420 | 41.570 → 28.976 | 107 → 0 | 0 → 0 |
| 768 KiB | 54.125 → 53.661 | 189.937 → 56.975 | 794,669 → 0 | 1 → 0 |

旧版 384 KiB 的首次池化分配摊入 B/op，allocs/op 为整数。768 KiB 平移组的新旧耗时范围分别为 55.802–74.041 和 188.163–196.529 µs/op。结果反映本机内存路径，外部吞吐取决于目标与链路。

`TestBlockedTCPClockShiftResources` 固定两个逻辑核，四条已发出首帧的会话热切到同一新分支。四个 `net.Pipe` 接收端各只读首批的一部分，让写协程同时阻塞在同一张 768 KiB IDR 上。每点两次 GC。以各进程内的阻塞点减去就绪点再取中位数，存活堆增量从 4,104,032 B 降至 925,504 B，RSS 增量从 4,240 KiB 降至 1,596 KiB。关闭后存活堆中位数分别为 500,048 和 499,552 B，均保有 6 个文件描述符，协程从 10 回到 2。另在新版实际回环 TCP 运行 32 路连接，读完两帧后一半发 FIN，一半由网关取消，文件描述符 7 → 71 → 7，协程 2 → 66 → 2。真实回环接收端停止读取时，2,118,124 字节的帧写出 65,044 字节后约 5 秒超时并释放订阅。

纯 Go 回归包含每片 1、1399、1400 和 32200 字节、13 段 PES、正负偏移、33 位 PS 与 32 位 RTP 回绕、末段截断时零写出。换代恰好截断 UDP 的 PTS 或 TCP 批次的 DTS 时，先用同一偏移补全时钟，再用零字节结束旧 PES，逐包核对没有旧载荷、后续旧包或视频结束标志。定向 race 在 Standard 三轮、Lite 和 Lite-Web 各一轮通过。

FFmpeg 4.4.2 和 8.0.1 各跑三轮 Standard 定向 race。每轮先用已发送过数据的 TCP 会话换绑到较早时间线，新分支的 H.264 + PCMA、HEVC + PCMU 各含 18 张 320×240、25 fps 的动态画面和 36 包音频。IDR 另加 768 KiB 填充。接收端跨回绕逐包核对 RTP 序号、时间戳和 PS 字节，参考由第二个封装器在已平移的 AU 上独立生成。六轮共 216 张画面解码后逐张匹配，432 包音频全部匹配。每轮 H.264、HEVC 在解码顺序分别出现 6、11 次正常 B 帧 PTS 回退，DTS 回退为零。最后一包音频比最后写出的 B 帧领先 60 ms。按显示时间排序后，每帧都对应同刻及 20 ms 后两包音频。虚拟时钟最长写帧间隔 40 ms。

同批回归还覆盖连续解封装时的旧 PES 补齐、再次换绑，以及有慢端时两种编码的恢复。快慢端最长写出间隔分别为 40 和 320 ms，队列及订阅回收。Windows amd64 和 Linux ARMv7 的 GB 测试程序已交叉编译。这里的音画时序与解码结果来自本机合成信号，实际平台同步、网络卡顿、长时资源趋势和设备性能另验。

```sh
GOMAXPROCS=1 go test -run '^$' -bench '^BenchmarkSharedTCPFrame$' -benchmem -benchtime=170ms ./internal/gb28181
GOMAXPROCS=2 go test -count=1 -v ./internal/gb28181 -run '^TestBlockedTCPClockShiftResources$' -tcp-playback-peers=4
GOMAXPROCS=2 go test -count=1 -v ./internal/gb28181 -run '^TestConcurrentTCPPlaybackResources$' -tcp-playback-peers=32
GOMAXPROCS=2 go test -p 1 -race -count=3 -run '^Test(PSClockShiftFragments|RTPWriterShifted.*|BlockedTCPClockShiftResources|TCPPartialProgramStreamRecoveryHonorsOriginalDeadline|ReloadSwitchesHealthyDialogWhileTCPWriteIsBlocked)$' ./internal/media ./internal/gb28181
GOMAXPROCS=2 go test -p 1 -race -count=3 -run '^Test(ShiftedTCPBFramesDecoded|PooledPSBlockedPeerDecodedRecovery|TCPPartialProgramStreamRecoveryDecodesWithoutReset)$' ./internal/gb28181
```
