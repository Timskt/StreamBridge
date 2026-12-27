# 场景导演

场景导演负责在一个源和一个共享滤镜模板上管理常驻与临时滤镜图层。Standard 可把一个受控本地 MP4/MKV/TS 作为有限时全屏视频图层，结束后恢复摄像机画面。音频可选择摄像机、静音、素材音轨或混音。工作台也可在兼容浏览器中预览素材。导演图层追加到共享滤镜分支，同一源与模板的所有目标共用一次拉流、滤镜编码和输出扇出。

本文件记录当前代码状态、已确认的配置与接口合同、后续实现步骤和验收证据。设计要求与已实现能力分开记录。没有本机测试、浏览器测试或现场证据的项目不会标记为已完成。

## 当前状态

截至本文件更新时，仓库已有 `Filter.Scenes`。它由 `schedule` 和 `layers` 组成，`FilterPlan.At` 会在时间窗口命中时把场景图层追加到永久图层后面。`internal/config/scene_test.go` 覆盖了时间表命中、图层顺序、JSON round-trip 和图层上限。这个能力不包含实时导演动作，也不等同于 `director_scenes`。

仓库已有检测框 TTL 和动态文字素材更新。它们分别由现有检测框接口和 overlay 更新路径处理，不能作为场景导演 API 的实现证据。阶段一导演代码已经提供独立仲裁、应用分支和编辑器路由。

`Filter.director_scenes`、POST /api/director、导演运行时仲裁器、图层工作台和共享滤镜分支已实现。配置/API/app focused 标准与 race 测试通过。可选 MQTT、告警 fault 和 trigger_schedule 已接入。全幅视频场景支持 camera/mute/asset/mix，TestSceneAudioPlayback 覆盖本机合成音视频、短音轨、片段恢复、时序和遮罩。浏览器工作流 smoke 已覆盖版本恢复、HTTP 防抖、周期触发、变量变化和退出回收。

## 配置合同

每个滤镜可声明 `director_scenes`。每个条目至少包含下列字段。

```yaml
filters:
  - id: main
    layers:
      - type: mask
        full_frame: true
    director_scenes:
      - id: alert
        name: 告警
        layers:
          - type: text
            text: ALERT
            x_percent: 50
            y_percent: 10
        audio: camera
        priority: 100
        cooldown_ms: 30000
        debounce_ms: 500
```

字段约束如下。

| 字段 | 约束 | 说明 |
| --- | --- | --- |
| `id` | 使用现有安全标识规则且在同一滤镜内唯一 | 作为触发、状态和历史记录的稳定引用 |
| `name` | UTF-8 显示名称 | 不能替代稳定的 `id` |
| layers | 导演场景的滤镜图层集合 | 追加到共享滤镜分支，源视频持续来自摄像机 |
| `audio` | 必须为 camera、mute、asset 或 mix | 素材音轨要求同一场景含启用视频层。mix 将摄像机与素材音频各半幅混合 |
| `priority` | `-1000` 至 `1000` | 数值越高优先级越高，平级仲裁继续比较激活时间和 action ID |
| `cooldown_ms` | `0` 至 `600000` | 场景结束或取消后禁止再次触发的时间 |
| `debounce_ms` | `0` 至 `60000` | 相同触发在合并前必须稳定的时间 |
| `trigger_alerts` | 可选，最多 8 个互不重复的标准告警原因 | 状态采样发现匹配告警时以 fault 模式触发，告警清除时取消。冷却拒绝在截止后重试，冲突有界重试，重复事件不洪泛 |
| `trigger_schedule` | 可选，复用 IANA `Schedule` | 一秒监测器在窗口内触发一次，窗口结束清理并恢复。跨午夜按开始日归属；手动取消抑制当前窗口；cooldown 到期重试 |

在导演图层上配置每轨时间轴时，图片的 scale 是相对倍数，rotation 是按度线性插值。crop 层的 X/Y 是可移动范围的归一化位置，crop 宽高不变。轨道总览每轨绘制一周期内的关键帧并标注总播放次数，最多 32 层 × 32 个关键帧标记，不会按最高 100 次 loops 展开数千个 DOM 节点；全局刻度仍包含播放总时长。例如下列图片只在同一滤镜分支内缩放和旋转，裁剪层只移动画面窗口。

```yaml
director_scenes:
  - id: detail-pan
    name: 细节巡看
    layers:
      - type: crop
        width: 1280
        height: 720
        keyframes:
          frames:
            - {at_ms: 0, x: 0.1, y: 0.1}
            - {at_ms: 3000, x: 0.7, y: 0.6}
      - type: image
        file: logo.png
        width: 160
        height: 90
        anchor: center
        x: 640
        y: 360
        keyframes:
          frames:
            - {at_ms: 0, scale: 1, rotation: 0}
            - {at_ms: 3000, scale: 1.5, rotation: 90}
```

`layers` 复用已有安全图层校验。全画幅 image 使用 `full_frame: true`，按 contain 等比居中，留白为黑，替换对应摄像机像素。全画幅 video 使用 `full_frame: true` 和受控素材文件名，只接受已经通过本地 bounded ffprobe 检查的 MP4/MKV/TS。一个滤镜模板最多一个启用的视频素材图层，视频到 EOF 后 FFmpeg overlay 回到摄像机输入。其后的 mask 仍生效。配置会拒绝可覆盖 mask 的顺序和 director mask 组合歧义。全画幅媒体不接受 opacity、尺寸、坐标或 keyframes。每次 worker 启动前会以流式复制在私有临时目录暂存最多 256 MiB 的素材，再校验该暂存副本；关闭 worker 时删除文件。视频以 FFmpeg 软件解码，额外占用一个解码输入和每个共享滤镜分支的一次编码。

配置加载、YAML 编辑、API 保存和 Web 草稿必须使用同一份校验规则。保存前要完成 dry-run 校验，失败时保留原配置。环境变量占位符和秘密引用必须按现有工作台规则保留，任何状态、历史和导出内容不得回显凭据。

## 实时 API 合同

导演动作使用认证同源的 POST /api/director。trigger 需要源、滤镜、1–128 字节安全 ASCII id、已配置的 scene、mode 和模式约束的 ttl_seconds。set 持续到下次 set 或取消。insert 是复用摄像机画面的临时滤镜场景，到期后重新仲裁并恢复较低优先级场景。overlay 与主场景并行追加图层。fault 使用配置好的优先级，持续到 TTL 到期或取消。cancel 只接受 id，renew 接受 id 和 1–3600 秒 TTL。Web 生成 web- 激活 ID，并在响应不确定时复用同一 ID。状态返回 active、pending、overlays、next_change 和最多 32 条进程内事件。错误正文不包含请求 ID 或凭据。

| 动作 | 预期作用 | 当前状态 |
| --- | --- | --- |
| `status` | 查看活动场景、剩余 TTL、仲裁结果、等待原因和故障状态 | 已接入应用与编辑器路由，包级测试通过，浏览器 HTTP 冒烟待补 |
| trigger | 创建或更新一次场景激活 | 已接入应用、编辑器路由和可选 MQTT 入口，本地 API 与 fake broker 测试通过 |
| cancel | 取消指定活动并重新仲裁 | 已接入应用与编辑器路由，标准测试和 UI fake API 冒烟通过 |
| renew | 在上限内替换活动实例 TTL | 已接入应用与编辑器路由，标准测试和 UI fake API 冒烟通过 |

动作处理要使用单调时钟计算 TTL、debounce、cooldown 和 timeline 播放时间。墙上时钟跳变不能延长活动场景或使场景提前结束。重启后的历史可以保留审计信息，但不能假定内存中的活动场景跨进程继续运行，除非后续实现明确提供持久化恢复。

## 运行时实现与计划

应用层为每个源和滤镜模板建立一个共享导演状态。导演图层合入共享滤镜分支，配置可验证的遮罩顺序并保留输出 fanout。场景编辑保持激活 ID/TTL；仅 metadata 修改不会重启 media worker，图层变化仍等待关键帧。Chrome/local backend integration 已通过 decoded pixel、save/apply、renew/cancel、TTL restore、变化 RTSP access units 和 preview reader recovery。

全屏视频素材沿摄像机时间线作为 secondary FFmpeg input 合成。素材音轨使用同一个 FFmpeg 进程解码，输出 8 kHz 单声道 G.711。只允许受控本地文件，验证目录上限、媒体元数据和同名路径，不接受 URL。素材故障会使当前滤镜 worker 失败并按现有退避重试，绝不把未遮罩摄像机原画作为替代输出。视频播放需要配置 `FFPROBE`，素材复制在 worker 创建时产生磁盘 I/O 和最高 256 MiB 的暂存文件。

全画幅图片视觉测试用实际编码/解码确认底图摄像像素被图片替换、contain 黑边、PNG alpha 及后置 mask。每路活动 rendition 持有一个扩展媒体 PTS 动画时钟。FFmpeg 编码进程或输入 decoder 重启、视频不连续恢复时，关键帧仍按恢复后视频 PTS 继续既有动画相位。有效配置换场景或动画内容后从新时间轴首帧开始，输出 idle 且所有订阅释放后清空该时钟。每层动画可配置 0–3600 秒 offset_ms，使用同一 rendition 媒体时钟。text/clock/image 支持位置与透明度，image 另支持 0.1–4 倍缩放和 ±360 度旋转，crop 支持在固定裁剪尺寸内平移。Filter visual 测试覆盖 offset 前保持首帧、不同轨道 PTS 对齐、低 FPS、有限循环、四种 ease、扩展 PTS wrap、裁剪平移、图片缩放/旋转、encoder 重启相位连续、尺寸切换、PNG alpha、PTS/DTS 与隐私遮罩。

图片只解码一次并由 FFmpeg loop filter 重用，动画时间使用媒体时基和当前滤镜 FPS 上限（FPS 为 0 时跟随输入），最高 240 fps，不创建额外 Go worker、goroutine 或定时器。缩放后的图片尺寸受当前输出画布约束；动画旋转先把输入限制在能让旋转对角线容纳于输出画布的范围，再生成透明旋转帧。动画 scale/rotate 每帧增加图像处理。BenchmarkAnimatedImageTransform4K 在 i7-10700K / FFmpeg 4.4.2 上对 H.264 3840×2160 10 fps 输入、同分辨率 10 fps 输出、320×180 图片中心动画各处理 10 帧，static image 约 13.45 fps，scale+rotate 约 12.65 fps，Go 测试 harness 分配约 13.48 MiB 与 13.75 MiB/op。单次命令树峰值 RSS 225.6 MiB，包含 Go 测试进程和 FFmpeg 子进程，无法拆分归属。该结果只适用于该工作站和此合成样本，低配 CPU/RSS、25 fps 和 ARM 设备仍待专项测量。动画透明度仍需共享滤镜图中的整帧 blend 分支，位置/裁剪平移不增加整帧 blend。

视频图层可选 `audio`，省略时继承滤镜。导演活动中主场景的音频策略优先于叠加层。素材选择第一条音轨，保留相对画面的起始偏移，短音轨补静音。混音按采样对齐，两路重叠时各半幅。摄像机有音轨时保留原律，纯视频输入使用 PCMA。有限图层结束后恢复基线音频。素材队列上限两秒，每种混音律共享 64 KiB 查找表。

仲裁器需要对下列规则给出可重复结果。

- 优先级决定互斥场景的选择，数值较高者胜出。
- 同一优先级先比较 `ActivatedAt`，较新的激活胜出。激活时间也相同时按 action ID 的字典序比较，字典序较大的 action ID 胜出。
- Active 和 overlay 列表按优先级、激活时间、action ID 升序排列。overlay 按这个顺序从低到高绘制。
- debounce 采用 trailing quiet interval。每次相同 pending action 的重复触发都会把 ready 时间推迟到最后一次触发后的 debounce 间隔。
- TTL 从 debounce 到期并实际激活的 ready 时间开始计时。
- cooldown 从实际激活时间开始计时，结束或取消后的再次触发受冷却截止时间约束。
- cancel 立即撤销对应请求，恢复动作由仲裁结果和关键帧边界决定。
- renew 只能延长仍然有效的请求，且受 TTL 上限限制。
- TTL 到期使用单调时间结束场景，不能留下悬挂图层或计时器。
- fault 进入安全失败状态，隐私遮罩失败时禁止输出未遮挡原画。

切换应尽量保持现有会话、音视频时间线和下游订阅。编码图层或音频策略变化需要等可解码关键帧再发布。目标队列仍按字节、帧数和年龄分别有界，慢目标不能阻塞快目标。

## 浏览器交互热点与图层分组

每个场景最多配置 16 个热点，使用百分比坐标、正尺寸、唯一 ID 和不重叠区域。热点定位在工作台预览画布上，允许动作只有切换已配置场景和通过认证工作流输入触发节点 ID。事件包含源、滤镜、场景与热点 ID，不访问任意 URL，不调用物理 PTZ。

场景图层的 group 是最长 64 UTF-8 字节的作者元数据。它只用于编辑器的选择、分组、批量显隐/锁定和组内拖动，不参与 FFmpeg 图或输出视频。每个热点只产生配置 JSON 和最多一个预览按钮，不启动媒体 worker 或改变拉流/编码数量。组操作保存在场景层配置，编辑锁定属于当前会话状态。

## 完整用户范围

下表保留完整需求，即使某项尚未进入当前迭代。状态只根据代码、自动化测试、浏览器证据或现场证据更新。

| 能力 | 当前状态 | 证据 | 后续验收 |
| --- | --- | --- | --- |
| `director_scenes` 字段和边界校验 | 阶段一已实现 | `internal/config/director_test.go` 覆盖 YAML/JSON round-trip、ID 唯一性、音频枚举、优先级、时限、图层和总量边界。focused config 标准与竞态测试通过 | 验证实际部署配置和现场编辑流程 |
| `POST /api/director` 的 status、trigger、cancel、renew | 阶段一已接入 | `internal/editor/director.go` 和 `internal/app/director.go` 已接入认证同源 JSON 路由。focused app/editor 标准与竞态测试通过 | 浏览器 HTTP 冒烟、现场认证和状态页面待核对 |
| set、insert、overlay、fault 模式与 TTL | 阶段一已实现 | `internal/automation/director_test.go` 和 `internal/app/director_test.go` 覆盖仲裁、到期、取消、续期、debounce、cooldown 和故障状态。排序语义见上文 | v0.8.2-dev 已部署，现场未触发 |
| 基线图层上的临时场景叠加 | 阶段一已实现 | 应用测试核对基线遮罩、camera/mute、恢复、共享 output fanout 对象和 FFmpeg 编解码像素。`TestReloadHotSwitchesPrivacyMaskForActivePlayback` 覆盖活动点播中热切换、场景遮罩和取消恢复 | 需要浏览器实际视频像素和关键帧连续性证据 |
| 受控媒体库导入与视频浏览器预览 | Standard 源码已实现，v0.8.2-dev 已部署 | asset tests 和 Chrome fake API 覆盖导入/校验/视频文件首帧；Director smoke 覆盖素材选择与草稿 | Windows 新版现场未导入素材 | 目录写权限、ffprobe 和 FFmpeg 峰值及真实输出仍待验收 |
| 全画幅图片场景临时插入并恢复 | 支持 full_frame image + Director TTL 仲裁 | TestFullFrameImageFitsCanvasAndPreservesMasks 验证像素、contain、透明和后置遮罩 | v0.8.2-dev 已部署，未现场触发 | 接收端连续出流、异常恢复和资源 |
| 临时视频全屏播放和恢复 | Standard full-frame video + Director insert/TTL，音频 camera/mute/asset/mix | TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask、TestSceneAudioPlayback 和 scene smoke | v0.8.2-dev 已部署，未现场触发 | 多目标持续播放、坏素材、CPU/RSS/暂存盘和接收端音画 |
| 位置、透明度、缩放、旋转和裁剪平移关键帧 | text/clock/image 支持位置/透明度；image 支持受界限缩放/旋转；crop 支持固定输出大小的 X/Y 平移。导演编辑区列出同场景动画轨道，共享媒体时钟、起播延迟、关键帧位置和总播放头，修改参数时即时更新轨道 | FFmpeg visual 解码覆盖图像缩放/旋转、裁剪平移、低 FPS、轨道延迟起播、loop/ease、32/33-bit PTS 扩展回绕、尺寸和分辨率变化、PNG 透明、PTS/DTS、隐私遮罩和编码 worker 重启后相位连续。Chrome smoke 覆盖 transform 字段、裁剪位置字段、两条延迟不同轨道、最长时长合并、轨道选择和 390 px 窄屏 | 单图层浏览器预览是近似渲染，不代表 FFmpeg 全合成。动画曲线、完整合成预览、低配 CPU/RSS/吞吐预算仍待实现或验证 |
| HTTP API、MQTT、受限脚本和调度触发 | 认证 HTTP/MQTT 入口、版本化 DAG、白名单 DSL、周期/日历/告警、调试和隔离回放 | automation/editor Standard/race、workflow-smoke 桌面/移动、fake telemetry adapters | 真 broker/工业设备/模型未验证，多租户 RBAC、通用语言 sandbox 未实现 |
| 确定性优先级、cooldown、debounce、cancel、renew、fault | 阶段一已实现 | automation/app focused standard/race覆盖精确顺序、trailing debounce、TTL、告警和schedule重试 | 真实网络和现场时序仍待核对 | 接收端持续变化画面和现场时序 |
| 显式音频 camera、mute、素材和混音 | 四种策略已实现 | `TestSceneAudioPlayback` 验证两路音源、短音轨补静音、摄像机恢复、帧连续、遮罩及 worker 回收，`TestSceneAudioRejectsMissingTrack` 覆盖素材校验 | 需要真实接收端音画同步与切换边界证据 |
| 共享解码、共享编码和资源预算 | 阶段一复用现有共享分支，预算证据待补 | 应用测试核对同一 variant 的 output fanout 保持。尚无导演专项 CPU、RSS/PrivateBytes、Go heap、FFmpeg 样本 | 现场和长测待核对。记录 CPU、RSS/PrivateBytes、Go heap、FFmpeg、延迟、首帧和空闲释放 |
| 隐私 fail-closed | 基线规则已接入，导演故障注入待补 | 配置和应用路径保留永久 mask，尚无导演故障输出像素证据 | 现场未验证 | 遮罩失败时停止或输出安全占位，严禁回退原画 |
| Web 场景工作区 | 实时输出、临时草稿处理预览、原画对比、场景库、属性面板、可排序图层条、多选分组/批量操作、网页热点、拖动吸附、撤销重做、素材、Schedule/alert、逐图层关键帧编辑和运行状态均有源码入口 | `TestDirectorBrowserAgainstLiveGateway` 与 `director-live-smoke.cjs` 使用真实 Go Gateway、FFmpeg、loopback fake RTSP camera 和 Chrome 检查实际解码像素、热更新、遮罩、持续变化帧、单次拉流、会话保持及 reader 回收；`director-smoke.cjs` 覆盖桌面/移动布局、图层多选、持久分组、批量显示与锁定、组内拖动、位置撤销重做和关键帧交互。MJPEG 回退不携带 PTS，WebCodecs 对照页只报告两路 PTS 差值，不能保证播放器以同一个源帧同步显示 | v0.8.2-dev 已部署，未现场编辑场景；本机 fake camera 和浏览器不代表真实 GB 平台或嵌入式播放器互操作 | 跨层多轨曲线、完整合成预览、现场目标输出连续性和专项资源长测仍需补齐。热点的 workflow/input action 已通过本机真实 Gateway 接口执行配置节点并写入测试变量，但未对现场 broker、输出接收端做互操作验证 |
| 向导与专家编辑模式 | 已接入源码和浏览器 smoke | 向导以常用用途创建可编辑草稿，滤镜页有 12 个类别化效果预设，浏览预设不触发 Director action 或修改活动配置；专家使用完整图层属性，编辑偏好保存在浏览器 localStorage | v0.8.2-dev 已部署，现场未编辑 | 场景级组合模板、模板实测资源预算、接收端兼容性分析和可访问性细化 |
| 草稿、校验、模拟、应用和撤销状态 | 阶段一部分已实现 | Web 提供保存草稿、保存并应用、配置校验、运行状态、撤销和重做。独立模拟状态和完整历史仍待补 | 验证状态区分、失败恢复、版本差异和无媒体重连的应用范围 |
| TTL、历史和运行状态展示 | 当前状态与有界事件记录已实现 | API status 覆盖 active/pending/overlays/next change/events；race/browser tests | v0.8.2-dev status 可访问，现场未执行 Director 动作 | 持久历史、跨重启恢复和动作审计未实现 |

Director 已有本机 Gateway/Chrome/fake RTSP 的连续出帧与像素测试，场景音轨包括 camera、mute、asset 和 mix。Windows v0.8.2-dev 已部署，最终源码 v0.8.9-dev 含动画运镜、轨道总览、encoder 重启相位连续和主备恢复回切，本机 18 包构建与回归已验证，尚未部署。现场未触发导演动作，真实平台接收端解码证据仍未知。

场景图层的 group 是最多 64 字节的作者元数据。工作台支持 Shift/Ctrl/⌘ 多选、分组/取消分组、批量隐藏/显示、锁定/解锁和删除。拖动画布中的分组成员会同步移动未锁定组员及显式关键帧坐标，撤销/重做恢复整个位置快照。director-smoke.cjs 在真实 DOM 上核对这些操作。渲染器忽略分组元数据，不增加每帧或每路媒体处理成本。

## 复合画面的 G.711 音频选择

Standard 拼接源可选 `composite.audio_source`，值必须是 `composite.sources` 里的一个直连源 ID。省略字段表示静音。运行时只透传选定来源的一路 8 kHz 单声道 G.711 A-law/μ-law 与原始 PTS，经独立音频时钟基准映射到复合画面的共同拼接起点；视频仍由 FFmpeg `xstack` 编码为 H.264。音频不进入 FFmpeg 视频解码/合成路径，也不混音。每个唯一 camera 仍只订阅一次。

等待各 camera 的可解码随机访问帧时丢弃早到音频，视频起播不等待音频。音频过期、丢包或乱序时丢弃受影响音频单元，不重置视频解码。选定源重连后从新的时钟基准恢复 G.711；若采样率、声道或编码变化，worker 需要重新建立 PS 流映射并等待视频随机访问帧。输出队列仍由每目标有界 Fanout 管理，G.711 缓冲沿用有界输入单元，不为重复画格创建附加订阅。

本机 `TestLiveMixedGrid` 覆盖选定 A-law、PS PTS 与音视频时间对齐以及 video-discontinuity 后音频恢复；另外三个 composite audio tests 覆盖默认静音、payload 所有权、乱序音频丢弃和基准时钟映射。连续五轮及 race 下两轮通过，未做真实 GB 或 RTSP 接收端的音画互操作测试。此能力只说明拼接输出的单一 G.711 来源选择。

## 测试矩阵

实现完成后至少需要以下本机证据。

1. 配置校验覆盖合法边界、越界、重复 ID、未知音频值、非法资产和隐私图层覆盖。
2. API 测试覆盖认证、CSRF 或同源约束、四个动作、四种模式、TTL 边界、并发请求和历史脱敏。
3. 固定单调时钟测试覆盖优先级、平级顺序、debounce、cooldown、cancel、renew、fault 和到期清理。
4. 媒体测试使用受控图片和视频，核对实际像素、关键帧、PTS/DTS、音频选择、恢复和安全占位。
5. 共享资源测试证明同一源和模板只拉流、解码和编码一次，并记录每个目标的队列与资源预算。
6. Web 测试覆盖预览、属性、时间轴、向导和专家模式，桌面与移动视口均检查键盘、焦点、响应式布局和错误状态。
7. 长测覆盖重复触发、快速取消和续期、弱网、断开重连、空闲释放、内存趋势、句柄和 goroutine。

基于运行告警、配置 schedule 与工作流触发器的调度已有代码和本机验证。全幅图片/视频、受控目录、素材音轨策略、在播场景热更新、隐私层和关键帧后端已有源码与本机视觉证据。完整自由布局、动画曲线、输出端现场音画互操作和真实平台播放仍待验证。
