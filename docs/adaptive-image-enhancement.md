# 自适应画质增强与健康分析

Standard 在「画质增强」页编辑滤镜模板。GB、RTSP、SRT、WHIP、录像或预览绑定模板时，复用该来源的拉流连接。同一来源和模板共用一条 H.264 编码分支，各模板独立测光。画质处理沿用各输出已有的 G.711 和声道约束。

页面左侧是实时画面，右侧是模式、高阶算法、测光、局部处理、环境和参考图，窄屏依次排列。原画和草稿支持并排及滑动比较，可临时取一帧用于框选，关闭对照即释放。亮度和测光区可保留编码器和当前预览，改动采样频率、色彩、局部效果或参考图会重建当前滤镜分支并等关键帧。此期间保留输出订阅，可在分支状态查看编码恢复时间。

## 使用与配置

1. 选择来源和滤镜模板，从 32 个性能、环境光、业务与风格预设中选择起点，或改用「仅分析」「自动」「手动」。预设保留测光区、环境变量和参考图。自动模式按测光调整亮度和对比度。「色温检测与自动校正」在三种模式下观察冷暖趋势，自动模式可小幅校正偏色。
2. 在测光区框选主体或排除天空、车灯等区域。局部处理区支持提亮、压高光、增强细节和还原原始区域。坐标按源画面百分比计算。画质处理后应用隐私层，处理失败即停发该分支画面。
3. 观察亮度直方图、分位数、有效区域比例、参考差值、质量分和置信度。自动模式可锁定参数，或手动覆盖五分钟后恢复。环境辅助支持带 TTL 的 `namespace:key` 变量。可在「组合变量」同时填写照度、日照与天气，过期项各自退出计算。「变量中心 → 关联工作流与绑定」可直接定位到相应输入框。需要联动通知、变量或录像时，设置低分阈值，并在[工作流](workflows.md#画质连续低分)中选择「画质连续低分」告警。
4. 参考图可从受控素材库选取，或上传本机 PNG/JPEG。参考图至少 64×36、最多 921600 像素且每边不超过 1280。素材库保护草稿、已保存和运行配置中的引用，运行时只保留摘要。按取证需求和原有权限单独保留并访问原始录像。
5. 保存并应用后按目标绑定，查看该分支状态。暂时关闭再启用会保留草稿参数，将关闭状态保存后会清除增强配置。低配设备可先选极简档，每五秒测光一次，再按实际最大帧间隔和 CPU 预算决定是否加去噪或细节增强。

Web、配置 API 和 YAML 使用同一滤镜配置及校验。以下片段将天空从测光中排除，在主体区域补暗部，并允许业务变量提供短期照度辅助。

```yaml
filters:
  - id: gate-quality
    enhancement:
      mode: auto
      strength: 65
      sample_seconds: 2
      highlights: 32
      auto_color: true
      baseline: true
      persist_baseline: true
      alert_below: 65
      reference_file: gate-reference.png
      environment:
        kind: lux
        variable: business:entrance_light
      regions:
        - {x: 0, y: 0, width: 100, height: 12, exclude: true}
      zones:
        - {x: 20, y: 36, width: 60, height: 52, action: shadows, strength: 55, feather: 18}
```

删除 `enhancement` 即关闭。`mode: analyze` 让画质增强保持中性，并继续测光、应用其他图层和编码。局部处理最多 4 区，总面积最多一个完整画面，实际每区至少 8×8 像素。测光最多 8 区，排除优先，并保留至少 64 个有效样点。使用 `reference_file` 时，按采样区域在启动时计算参考摘要。将 `reference` 设为正整数可改用该次测光会话的首个样本作参考。

组合变量使用 `environments` 字段，最多三个不同的变量与类型。已有 `environment` 单变量配置继续兼容，两个字段互斥。可将上例的 `environment` 替换为以下内容：

~~~yaml
environments:
  - {kind: lux, variable: business:entrance_light}
  - {kind: daylight, variable: camera:is_day}
  - {kind: weather, variable: business:weather}
~~~

照度接受 0–250000 Lux 的数值，日照接受布尔值，天气接受 `clear`、`cloudy`、`rain`、`fog`、`snow`、`dusk`、`night`。对有效值按照度、日照、天气 4∶2∶1 加权。夜间判断依次采纳最优先的有效来源。每项在采样时独立检查 TTL、类型和范围。全部失效时回到画面判断。手动模式保留设置值。诊断只显示参与类型和失效数量。

### 画质证据与分时基线

对照参考图时比较四个区域的纹理边缘，跨排除区的边缘不计入统计。过暗、过曝、视场位移以及样点或原始纹理不足会暂停相关区域的比较。单区细节显著下降且至少两区稳定，或至少三区普遍下降，连续三次才提示检查。当前区、相对细节保留率和持续样本数可在「判定依据」查看。偏色、单色、低照和纹理下降提示供排查使用，具体成因需对照画面和现场条件。

分时基线同时报告当前亮度与清晰度差。桶达到六次有效采样后，偏离亮度过大或在相近曝光下清晰度显著降低的样本会保留诊断、跳过学习。连续三次清晰度偏低时提示检查同小时趋势。被排除的样本不延长该桶的有效期。

开启 `persist_baseline` 时还需开启 `baseline`。为每个网关实例配置独立的绝对目录 `STREAMBRIDGE_ENHANCEMENT_STATE`，限制为服务用户私有并置于素材目录之外。每条记录保存 24 个本地小时的亮度、细节和样本数摘要，按来源 ID、模板 ID、测光区和灰度或 RGB 模式区分。七天未更新的桶会过期。运行中每十分钟尝试写入，回收或切换基线时也提交，重新点播或重启后恢复。进程状态显示内存、读取中、可保存、已恢复、已保存或不可用。存储不可用时继续用当前会话的内存基线。草稿预览只使用其内存基线。

## 媒体路径与资源

- 原画、Lite、Lite-Web 无画质处理 worker。没有观看者、录像或预览时释放处理订阅、子进程、测光器和分时基线。等待编码额度时不占用上游订阅。
- 编码分支从已解码的画面分出测光支路。每 1–60 秒缩小一张至 64×36。默认灰阶每样本 2304 字节，启用自动色温时 RGB 每样本 6912 字节。私有 Matroska 时间戳的低位承载亮度、对比和色温，应用基于时间的图层和输出编码前恢复画面时间。该分支原子读取控制值，使用原有有界队列和关键帧恢复。
- 限帧和过载选帧在恢复画面时钟后执行，跳过已丢弃帧的模型、去噪、细节与局部处理。去噪按保留帧进行时域处理。启用局部还原原始区域或防抖时，先按解码帧率对齐原画或跟踪位移，再选帧。测光支路独立于两种选帧方式。
- 自动调节需连续两个样本形成趋势，并限制亮度、对比和色温每一步的变化。冷暖校正每步最多 2%，总幅度最多 8%。连续三次低分后提示。分时基线默认在内存中随分支回收。启用持久化时每个实例最多 64 条记录、256 KiB 快照和 128 项待处理工作，独立单 worker 完成原子写入，空闲退出。
- 去噪、去方块、细节增强、轻度去雾和柔边局部处理的成本随像素数增长。防抖和模型可改变画面空间关系，和任何隐私遮罩、模糊遮挡或马赛克层互斥。
- 可选 FFmpeg native 模型只从管理员目录 `STREAMBRIDGE_MODELS` 加载固定文件 `lowlight.model` 或 `sr2x.model`。配置绝对目录，只接受普通文件，单文件上限 32 MiB，私有临时目录随 worker 回收。应用前用 64×64 合成帧验证后端和模型，实际模型输入最多 921600 像素且每边至多 1280。模型输入、输出名为 `x` 和 `y`，超分模型按 2 倍处理，再恢复图层所用尺寸。部署需要适配的 FFmpeg 与模型文件。
- 资源页可查看分支 PID、CPU、RSS、帧率、编码延迟、启动分段、最大帧间隔和输入队列峰值及超限。192×128、10 fps、双目标共享的本机合成测试测得软件编码器约 1.1% 单核 CPU、50.3 MiB RSS、最大帧间隔 101 ms。64×36 测光约 21 µs/样本、0 allocs/op。

## 验收与待验证事项

| 需求 | 本机验证范围 | 证据 |
| --- | --- | --- |
| 测光和调节 | 分位数、排除范围、强灯保持、自动和手动、分析模式中性、锁定、覆盖时间、变量 TTL | `TestControllerModesLockAndExpiringEnvironment`、`TestEnhancementFlashRateOverrideAndNeutral`、`TestEnhancementTypedHintsTTL`、`TestControllerMeteringRegionsAndReferenceSummary` |
| 局部和高阶处理 | 四种局部动作、柔边、色彩、去噪、细节、去雾、去方块、防抖的合成画面解码。坏图、坏模型与大小限制 | `TestEnhancementZoneVisuals`、`TestEnhancementEffectsAndNeutral`、`TestEnhancementReferenceImageAndModelBoundaries` |
| 画质分析 | 质量分、连续低分、参考及差异、小时基线、疑似遮挡和样本重复 | `TestEnhancementReferenceAlertAndHourlyBaseline` |
| 纹理比较与基线判定 | 按区和全局纹理下降确认、排除暗／过曝／位移和不可比区域、重复异常样本不影响已学习基线 | `TestEnhancementDetailTrend`、`TestEnhancementDetailRejectsIncomparableSamples`、`TestEnhancementHourlyBaselineRejectsRepeatedOutliers` |
| 组合环境变量与工作流告警 | 三类型混合、部分／全部过期、无效与重绑、变量中心定位、授权读写、连续样本与新鲜度门槛、实际画质触发与解除各一次 | `TestEnhancementEnvironmentBindings`、`TestEnhancementCombinedEnvironmentTTL`、`TestEnhancementQualityAlertRequiresFreshSamples`、`TestWorkflowQualityAlertEdgesAndYAML`、`TestEnhancementBrowserAgainstLiveGateway` |
| 时序与隐私 | H.264/H.265 含 B 帧输入，逐帧 PTS 与遮罩像素，热调亮度、持续变化内容与同一编码器。Linux VAAPI H.264 实际编码解码 | `TestEnhancementH264HEVCReorderAndMask`、`TestEnhancementManualContinuous`、`TestEnhancementVAAPI` |
| 低帧率与过载 | 10 → 5 fps 时含局部原画还原和普通增强均为 16 帧、测光 4 次、PTS 步长 200 ms。25 fps 模拟过载时 H.264 与 H.265 均保留 56/80 帧，最大 PTS 步长 160 ms，末尾连续 19 步恢复到 40 ms。逐帧检查画面变化和遮罩 | `TestEnhancementFrameLimitKeepsTimeAndMask`、`TestEnhancementAdaptiveSelectRecovers` |
| 扇出与回收 | 双目标共享同一编码 AU，一次启动，取消订阅后上游和测光器释放 | `TestEnhancementSharedWorkerHotEditIdle` |
| YAML 与浏览器 | YAML 回读、Chrome 桌面 WebCodecs 与手机视口 MJPEG、实际亮度变化、原画对照、参考图上传和目录引用、删除保护、保存后保留原预览、退出回收，桌面逐项实播 32 个预设并核对灰阶/彩色 | `TestEnhancementConfigRoundTripAndAssetProtection`、`TestEnhancementBrowserAgainstLiveGateway` |
| 现场、功耗和硬件 | 待验真实摄像头和接收平台、ARM/ARMv7 高分辨率资源和热稳定性、VAAPI 以外的增强编码档、有效实训模型及 NPU | 现场和硬件待验 |
| 可选模型 | 合成低照度与放大模型分别从 H.264、H.265 输入回放，各检查 14 帧实际 H.264 解码、运动内容和时序，校验模型与隐私层互斥 | `TestEnhancementNativeModelsDecodedOutput`。模型质量需要受控标注场景与部署模型验证 |
| 画质趋势与自动色温 | 测光区排除、可信度和参考细节趋势。双版本 FFmpeg 实解每轮 56 帧，核对 28 个样本的调节步长、暖转冷、仅分析、运动、遮罩、PTS/DTS 与回收。[复现与结果](#自动色温与采样时钟) | `TestEnhancementColorConvergenceAndNeutralModes`、`TestEnhancementColorExclusionsAndEvidence`、`TestEnhancementDetailTrend`、`TestEnhancementLiveColorCorrection` |
| 分时基线持久化 | 本机重启恢复、配置区分、草稿隔离、到期、损坏、私有路径校验、独占、慢盘、队列上限和实例独立关停。Chrome 桌面与窄屏配置落盘并回读 | `go test -race -count=1 -run EnhancementBaseline ./internal/app`、`TestEnhancementBrowserAgainstLiveGateway` |
| 现场归因 | 雨丝、水滴、镜头污损、失焦和红外状态的具体归因待实现和标注验证 | 需受控标注数据与现场证据 |
| 打包和部署 | 见当前交付的构建、签名和部署记录 | 路线和发布记录 |

### 自动色温与采样时钟

2027-01-02，GitHub Actions 在 `5139c29` 上测得第 39 帧 U/V 为 134/122，超出自动校正两分量均为 124–132 的范围。本机用 `58f05e5` 相同的测试和增强代码复现。FFmpeg 向标准输出写视频，向标准错误管道写 PPM 测光样本。旧测试加速发送 2 fps 输入时只等视频输出计数，允许多帧在途。一次诊断中，第 39 帧发出前已收到 39 张画面，却只处理了 15 个样本，校正值仍为 0%，随后实解该帧为 135/121。两条管道的消费进度由不同协程推进。

加速测试现在每两帧核对一次视频输出和采样数，再推进下一个一秒媒体周期。生产路径仍按帧读取最近的控制值。每轮在原 10 秒截止时间内核对全部 56 帧和 28 个样本。连续两次测到同向色偏后开始调节，每次最多 2%，绝对值上限 8%。帧号从 0 开始，第 20 帧切冷光，第 46 帧原地切到仅分析。逐帧检查 45000 tick 的 PTS 步长、DTS 与 PTS 相等、移动亮块位置、相邻内容变化和隐私遮罩。第 10–19、38–45 帧全部检查收敛范围，第 46–55 帧全部检查回到源色。退订后确认编码器 PID 清零、测光器释放且上游订阅退出。

Linux amd64、Go 1.27.5、`GOMAXPROCS=2`、192×128 H.264。绑核让测试进程及其 FFmpeg 子进程共用一个逻辑 CPU。下表计数为失败轮数 / 总轮数，均开启 race。

| FFmpeg | 修复前常规 | 修复前绑核 | 修复后常规 | 修复后绑核 | 第 0、19、39、46 帧实解 U/V（修复后） |
| --- | ---: | ---: | ---: | ---: | --- |
| 8.0.1 | 0/16 | 5/16 | 0/16 | 0/32 | 121/135、124/131、131/124、135/121 |
| 4.4.2 | 0/16 | 6/16 | 0/16 | 0/32 | 121/135、124/131、131/124、135/121 |

另用临时 Go 测试覆盖文件按单调时钟每 500 ms 送一帧，下一周期发帧前先读状态确认两条管道已经跟上。每版各跑一轮，从开始送帧到第 56 帧输出均约 27.5 秒，输入队列峰值 1 帧，编码器只启动一次。FFmpeg 8.0.1 从等待关键帧到首次输出 36 ms，最长输出间隔 502 ms，末次子进程 RSS 采样 57.8 MiB。4.4.2 对应 41 ms、501 ms、50.6 MiB。上述为本机软件编码合成流短测，现场负载、硬件编码和长期资源趋势待验。

复测时将目标版本的 `ffmpeg` 与 `ffprobe` 排在搜索路径最前。以下示例用 Linux 逻辑 CPU 2，受限容器可换成允许的逻辑 CPU。

~~~sh
GOMAXPROCS=2 go test -p 1 -race -count=16 -run '^TestEnhancementLiveColorCorrection$' ./internal/filter
GOMAXPROCS=2 taskset -c 2 go test -p 1 -race -count=32 -run '^TestEnhancementLiveColorCorrection$' ./internal/filter
GOMAXPROCS=2 go test -p 1 -race -count=1 -run '^TestEnhancement(FragmentedPPM|H264HEVCReorderAndMask|FrameLimitKeepsTimeAndMask|AdaptiveSelectRecovers|ManualContinuous|SharedWorkerHotEditIdle)$' ./internal/filter
GOMAXPROCS=2 go test -p 1 -race -count=3 ./internal/enhance
~~~

### 限帧资源对比

Linux amd64、Intel i7-10700K、FFmpeg 4.4.2，使用相同的 1920×1080 H.264 合成源，30 fps 含 B 帧，120 帧输入，限到 10 fps。每轮解码、测光、去噪 45、细节 25、去雾 35、隐私遮罩后软件编码输出 40 帧，测光 2 次。仅更改选帧在处理图中的位置。表中 CPU 时间为子进程用户态和内核态之和，峰值取三轮中最大的进程 RSS。

| 选帧位置 | 平均 FFmpeg CPU 时间 | 平均离线处理耗时 | FFmpeg 峰值 RSS |
| --- | ---: | ---: | ---: |
| 去噪等处理之后 | 5960 ms | 3395 ms | 123.9 MiB |
| 去噪等处理之前 | 2708 ms | 1671 ms | 124.4 MiB |

选帧前移使这组样本的 CPU 时间下降 54.6%。以上为离线批处理，帧间隔和过载恢复通过单独的解码与时钟断言检查。Linux 复测命令为 `go test -run '^$' -bench '^BenchmarkEnhancementFrameSelection$' -benchtime=3x -count=1 ./internal/filter`。

### 画质档位成本

同一台 Linux 基准机使用 1080p H.264 含 B 帧的 120 帧合成片段，输入 30 fps。表中软件编码档输出完整 120 帧，每档运行三次，逐帧核对解码内容变化和 PTS/DTS。保留预设的采样频率，批处理阶段使用初始控制值。实播反馈另见下节。

| 路径 | 平均处理耗时／120 帧 | 平均 FFmpeg CPU 时间 | FFmpeg 峰值 RSS | 离线帧率 |
| --- | ---: | ---: | ---: | ---: |
| 原画 AU 扇出，单订阅 | 29.212 µs | 无子进程 | — | — |
| 仅分析 | 617.2 ms | 991.6 ms | 108.8 MiB | 194.4 |
| 极简增强 | 592.3 ms | 936.9 ms | 108.5 MiB | 202.6 |
| 均衡增强 | 1121.2 ms | 1744 ms | 114.6 MiB | 107.0 |
| 高画质增强 | 3260.8 ms | 5927 ms | 124.0 MiB | 36.80 |

原画行只测内存中的访问单元发布、单订阅消费、共享载荷和释放，0 allocs/op。耗时未计入网络、PS 和客户端解码。64×36 样本测得灰度约 22 µs、RGB 约 35 µs，均为 0 allocs/op。复测命令为 `go test -run '^$' -bench '^BenchmarkEnhancementProfiles$' -benchtime=3x -count=1 ./internal/filter`。

本机 Intel VAAPI H.264 走网关码率配置并验证了解码。Intel QSV 固定质量的直接 FFmpeg 实验可编码，网关保留的目标码率模式在 iHD 22.3.1／MFX 1.35 上失败。该 QSV 环境的增强路径仍待验证，NVENC、Rockchip、VideoToolbox 和实际 ARM 环境也待验证。

### 浏览器持续播放实测

设置 `STREAMBRIDGE_ENHANCEMENT_BROWSER=1` 启用本机 Chrome 回归。用合成 RTSP 输入检查解码后帧内容和相邻帧绘制时间。下表为一轮测得的 RGB 采样区亮度中位数与最长画面间隔。每种视口各触发一次上游 PLAY，退出后订阅、测光器和编码分支均释放。

| 视口和解码路径 | 变化帧 | 亮度中位数 | 同编码器调亮 | 重建处理图 |
| --- | ---: | ---: | ---: | ---: |
| 桌面 1366×900，WebCodecs | 64 | 119.4 → 156.6 | 110 ms | 687 ms |
| 手机视口 390×844，MJPEG | 28 | 116.8 → 156.6 | 319 ms | 403 ms |

桌面逐一保存并应用 32 个预设，每个检查至少 7 帧和色彩。首次「停车场」切换时出现一次队列溢出，最长间隔 3556 ms，超过 2500 ms 门槛。保留门槛并增加切换前后的队列、启动、编码时延记录。随后多轮通过，每轮 224 帧，最长间隔为 1044–1915 ms。2026-12-31 使用本机 FFmpeg 8 和 Chrome 跑 Standard race，桌面预设最长间隔 1140 ms，编码器峰值采样 RSS 为 59.0 MiB。首次停顿的具体成因仍待定位。现场容量仍须测首帧、最长停顿、功耗、温升及长时 RSS 趋势。

组合变量在桌面和手机测试分别持续输出 191、76 帧，最长间隔为 161、309 ms，覆盖缺失、无效、部分和全部过期、重新绑定、变量中心关联定位及独立账号写权限。画质告警在两种视口各出现和解除一次，桌面 77 帧、手机 26 帧，最长间隔分别为 111、306 ms。逐次核对实测分数与阈值、执行历史从一条增加到两条、变量值从 `raised` 变为 `cleared` 且修订号严格递增。两种边沿的隔离模拟均保留原变量修订和历史，越权输入被拒绝。告警和组合设置在测试期间保留同一编码器，页面在 320 像素宽度检查布局。Chromium 使用桌面与移动视口，实体移动设备和现场平台待验。

2026-12-31 复测三变量组合，桌面移动画面 192 帧、最长间隔 268 ms，手机视口 37 帧、508 ms。画质告警触发至解除期间，桌面 79 帧、136 ms，手机视口 14 帧、516 ms。同一编码器实时调亮期间，桌面 67 帧、108 ms，手机视口 18 帧、514 ms。需要重建图的操作最长间隔分别为 801、970 ms。每个视口一次合成 RTSP PLAY，离开后无活动会话、编码分支或测光状态。
