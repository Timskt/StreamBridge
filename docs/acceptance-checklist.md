# StreamBridge 持续验收清单

这份清单是每个开发阶段开始和结束时的固定核对表。状态分为四类，避免把代码存在、自动化测试通过、现场部署完成和真实外部互操作混为一谈。

- **已实现**：代码路径和配置入口已经存在。
- **本机已验证**：使用 loopback fake RTSP、SIP、RTP、ONVIF、FFmpeg、SRT 或 WHIP 对端验证。
- **现场已验证**：已部署到授权的 Windows 主机，并通过只读状态或本机 HTTP 检查。
- **待外部互操作**：需要真实平台、接收器、浏览器解码能力或硬件，不能用 fake 测试代替。

## 核心媒体链路

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| 单路 RTSP 拉取，多 GB/RTSP/SRT/WHIP 目标扇出 | 是 | fake RTSP、扇出和慢目标测试 | Windows source 持续 `streaming` | 真实平台的多目标播放仍需外部互操作 |
| PS 只封装一次，目标独立队列和重连 | 是 | PS、队列、重连、重复点播测试 | Windows 帧计数持续增长 | 长时间弱网现场样本 |
| H.264/H.265 原画 | 是 | fake H.265 RTSP RTP→source→PS→GB SIP/RTP→独立 FFmpeg 解码，四次点播累计 64 帧逐帧一致、持续变化；另外 H.264/H.265 RTSP、WHIP、SRT fake 测试 | 当前 Windows 输入最近历史核实状态是 H.264 4K，当前版本尚未重新部署 | 真实摄像机/平台互操作、平台对 HEVC 的转封装和终端解码；滤镜输出与 GB/RTSP 的组合持续解码 |
| G.711 A-law/μ-law 原画 | 是 | GB/RTSP/WHIP 测试，SRT PCMA/PCMU 私有映射测试 | Windows camera-119 输入为 streaming；target-119 为 registered | 真实平台注册/播放以及 SRT 接收端是否识别私有音轨 |
| 拼接 `audio_source` G.711 passthrough | 是，单一选中来源可 passthrough A/U-law；空值静音；不混音 | `TestLiveMixedGrid` + 3 个 audio 专项，含共享 join 时钟 PTS、PS 时间戳、payload ownership、乱序 drop、recovery | 未部署，未在现场接收端验收 | GB/RTSP 接收器音画解码和低帧率长期同步 |
| WHIP H.264/H.265 + 8 kHz 单声道 G.711 | 是 | fake HTTP/ICE peer 覆盖四种组合 | 未连接真实 WHIP 服务 | 外部 WHIP 服务、NAT/TURN 和终端解码 |
| SRT H.264/H.265 + G.711 | 是 | fake SRT 接收端和 PMT/PES 校验 | 未连接真实 SRT 接收端 | 接收端对 `G711` registration 的兼容性 |
| RTSP 输出、主动发布和鉴权 | 是 | fake RTSP peer 与多读者测试 | 未在现场做外部 RTSP 互操作 | 现场接收器兼容性 |

## SIP、会话与恢复

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| REGISTER、Digest、续期、423/Min-Expires、Keepalive | 是 | fake SIP 注册和续期测试 | Windows v0.8.9-dev 的 target-119 registered，部署后活动会话为 0 | 真实平台注册长期行为、互操作和认证故障场景 |
| INVITE/ACK/BYE/CANCEL、Dialog、ACK 超时 | 是 | fake SIP 事务与会话测试 | 现场当前无活动点播时不主动触发 | 真实平台 BYE/CANCEL 组合 |
| Catalog 与 PTZ 边界 | 是 | fake MESSAGE/XML/ONVIF 测试 | 未向真实摄像机发送 PTZ | 真实 ONVIF 只读能力查询需单独授权 |
| 视频丢包、关键帧恢复、音频独立丢包 | 是 | RTSP recovery、弱网和 SRT 测试 | 现场被动观察 source 状态 | 现场弱网长测 |
| 在播配置热更新与隐私遮罩 fail-closed | 是 | app 级 FFmpeg 编解码像素测试，保持活动订阅 | 未在现场修改滤镜 | 现场实际滤镜负载和长 GOP |

## Web 工作台与用户体验

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| 局域网 HTTP 预览回退 | 是，MJPEG 兼容路径 | Playwright 验证认证、停止、重开、持续变化帧 | Windows `0.0.0.0:18080`、页面和认证已检查 | 现场浏览器实际视频解码仍需用户点播后核验 |
| WebCodecs 预览 | 是 | Playwright 及预览分帧测试 | 页面可访问 | 浏览器/显卡对 HEVC 的差异 |
| 实时预览、属性面板、图层编辑、排序、锁定、撤销重做 | Web 预览和工作区编辑已实现 | editor-smoke 的 1366×900/390×844 页面检查通过；真实 Windows LAN 4K H.264 预览 8 秒内 16/16 次像素采样不同，停止后会话和 FFmpeg 子进程归零 | v0.8.9-dev 现场配置未改动，Director 拖拽使用本机合成内容 | 外部平台播放器页与嵌入式 WebView 持续解码 |
| 编辑时原画/效果实时对照及确认后应用 | 当前已有源预览、滤镜配置和场景编辑，但未形成同画面原画与草稿效果并排/滑动对照及独立的编辑预览状态，不能据此称为完整实时效果编辑 | 待补 fake 连续源、滤镜分支真实编码解码、同帧/关联帧对照和 Playwright 参数交互验收 | Windows 已部署版本尚未验证该工作流 | 草稿编辑需实时更新独立预览，正式目标保持已应用效果；应用后按关键帧安全切换；遮罩 fail-closed；预览离页释放并记录延迟/帧间隔/资源开销 |
| 滤镜模板、原画分配、导入导出、隐私模板 | 12 个内置用途预设，模板仍可导入/复制/编辑/导出/分配；预设浏览或临时副本不改变目标 | editor-smoke 逐项创建、配置校验并删除黑白、镜像、降噪、去雾、Logo 水印副本；底层 filter visual 覆盖处理层像素 | 现场配置与实际滤镜输出未改；v0.8.7-dev 本机包已核验 | 模板实际 CPU/RSS 预算、现场输出和接收端兼容 |
| 状态、诊断、资源指标和历史恢复 | 是，含滤镜目标实际 FPS 与模板上限比较 | API/quality tests、新增 FilterFPS 诊断测试；v0.8.9-dev 认证状态接口现场通过 | 短测后 RSS 27.3 MiB、PrivateBytes 59.7 MiB、Go 堆 4.17 MiB、runtime 22.25 MiB，不能代表长期趋势 | 现场故障演练、资源组合长测和平台接收端关联 |
| 健康评分与分段诊断 | 已实现评分和现有输入/目标告警汇总；`/api/health` 额外返回运行时间、评分和脱敏来源/目标摘要 | status/metrics/health 单测覆盖运行、重试、停帧、注册状态、备用源和缺失采样器 | Windows 状态接口可读，认证 `/api/health` 可返回运行摘要 | 现场故障演练、评分变化与平台/浏览器接收端证据关联 |
| 主题、品牌 Logo/名称、完整场景工作台 | 配置/Web/API 品牌 schema 与工作台/登录页 Logo UI 已实现 | desktop/mobile Chromium smoke 覆盖品牌名/色/主题/Logo 选择/上传/登录预览 | v0.8.9-dev 提供品牌与外观设置页，现场品牌未改动 | 现场品牌图片、对比度和辅助功能 |

## 低配资源与稳定性

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| Standard/Lite/Lite-Web 构建分层与交付检查 | 是 | 最终源码 Standard/race 910 项、Lite race 646 项、Lite-Web race 648 项，均 28 包通过；go vet 通过。18 个 v0.8.9-dev 归档有版型/目标专属 CycloneDX 1.5 SBOM，SHA、结构、依赖引用和秘密扫描通过 | Windows Standard v0.8.9-dev 已部署；GitHub Actions 在线执行未验 | ARM 真机功耗与容量基准；发布签名和可信构建身份 |
| PS/队列缓冲有界、慢目标隔离 | 是 | 默认每会话 2048 KiB / 500 ms / 64 帧；每队列最多一个额外随机访问帧；普通预测帧仍受字节预算限制；RTSP 解码前分片累计、解码后 8 MiB AU 硬上限与队列 race tests | 现场无队列告警样本 | 弱网、大关键帧和超限拒绝计数现场样本 |
| Go heap、runtime sys、RSS、句柄、goroutine 采样 | 是 | Linux fake SIP/RTP 30 分钟、36,000 通 soak；运行峰值 heap 5,275 KiB、runtime sys 29,142 KiB、RSS 26,752 KiB、handles 10、goroutines 6；timer settle 后 heap 1,264 KiB，关闭后 heap 1,233 KiB/handles 9/goroutines 2，fd 10→10。另有 Windows v0.8.1-dev 31 点/30 分钟现场 idle sample | v0.8.1 空闲样本 heap 3.92–7.61 MiB、runtime 29.80–30.05 MiB、RSS 28.44–29.61 MiB、handles 257–269、goroutine 19 | Windows v0.8.2+ 的组合预览/点播/滤镜长测和 Windows PrivateBytes 趋势 |
| PrivateBytes/私有页、GC、线程、socket 与网络资源趋势 | 部分 | Windows process counters、Linux fake samples | v0.8.1 PrivateBytes 60.33–61.63 MiB；Windows thread counter未提供；source/target sessions为0 | v0.8.2组合预览/点播/重连样本，保留平台字段缺口 |
| FFmpeg 子进程回收 | 是 | Preview cancellation tests 和 Windows 现场进程采样 | v0.8.2 Chrome stop 后 FFmpeg child 为0；活动预览单子进程 RSS约69–70 MiB、PrivateBytes约75 MiB | 4K滤镜长会话/多模板 worker 峰值 |
| 播放质量验收 | 部分 | fake SIP/PS 和媒体集成检查帧、时间戳、音频、队列及回收；1080p 摄像机滤镜本机 Gateway 20 秒 500 帧、25.67 fps | 用户提供的 FLV 持续 60 秒，约 106 MiB，FFmpeg 按 1 fps 解码 60 帧且哈希全异；短时关闭后 Windows 会话从 1 回到 0，source 无丢包、目标保持注册 | 平台网页播放器的实际显示、A/V 同步和满帧率最长停顿仍待接收端证据 |
| 资源优先级与降级 | 部分 | 核心 GB、录像、RTSP、预览的有界队列和 FFmpeg 并发限制 | 现场资源字段可读 | 缺少按优先级自动降级缩略图/低优先级分支的完整验收 |
| Windows 自启动、回退和 Web 监听 | Standard v0.8.9-dev 已部署，保留前版回滚文件 | 版本与二进制哈希相符，计划任务 Boot trigger、Enabled/Running，Web 全网卡监听；登录文件哈希未变 | LAN 根路径 200、未认证 API 401、摄像机帧数持续增长、target-119 registered | Windows 组合压力和长时间资源样本；外部平台播放器页面的连续解码 |
| 分层资源预算与峰值门槛 | 已定义起始预算 | 本机基准、4K/低帧率、弱网和重复点播已有部分数据 | Windows v0.8.9-dev 的一次 4K LAN 预览采样已记录；未完成冷启动/空闲与各目标/滤镜/拼接/录像组合长测 | 以同一基准机复测冷启动/空闲、每路输入、每个目标、预览、滤镜、拼接和录像的 CPU、RSS/PrivateBytes、Go heap、延迟、带宽和峰值 |
| 池化、最少复制、有界队列和背压可观测性 | 源码有界且隔离，PS 和访问单元扇出路径为 0 allocs/op | PS buffer、精确预算关键帧、队列 age/bytes、AU fanout allocation test/benchmark、关键帧恢复和弱网 fake tests | 已观察输入帧增长 | 队列字节/帧数/年龄、关键帧等待、编码排队、释放原因和大关键帧策略的现场长测 |
| 性能工程护栏与功耗/热稳定性 | 已写入架构规则 | allocs/op、CPU、RSS、首帧和 soak 命令已存在 | 未做现场温升/功耗测量 | ARM/ARMv7、Windows、Linux 长测，记录温升、降频、功耗（可测时）和持续帧间隔 |

## 后续媒体与自动化清单

这些项目已经纳入总目标，但当前版本不能标记为已实现。每次阶段结束都要重新检查，不能用设计文档代替功能验收。

| 项目 | 当前实现范围 | 已验证证据 | 下一项可验收结果 |
|---|---|---|
| 同源多时间点画面与有界压缩环形缓存 | 有界编码访问单元历史缓存已实现，默认关闭。认证索引、PS 导出和关键帧对齐的 10 秒浏览器预览可设置 0–3600 秒历史偏移。WebCodecs 使用帧记录，HTTP LAN 使用有界 FFmpeg/MJPEG 兼容路径 | ring/app/editor tests 覆盖关键帧对齐、窗口截止、复制前预算、认证、并发和格式边界。浏览器 smoke 覆盖偏移 URL、MJPEG fallback 和历史片段 EOF | 现场设备画面与浏览器解码仍待核验。平台回放、压缩存储和断流恢复仍未实现；源级虚拟通道已实现，见下一行 |
| 高分辨率源框选多个虚拟通道 | 源级虚拟通道支持 `source#channel` 共享 Fanout、crop/scale/filter、独立 RTSP 输出、独立 GB Binding/Catalog/INVITE、主来源注册的共享多通道 Catalog 和可选独立录像；数字视角可以选择虚拟通道并作用于其独立变换 branch。认证 `GET /api/virtual-channels` 返回每通道状态 | config/app/editor/GB tests 覆盖配置校验、variant、点播分支、Catalog、共享身份状态关联、录像开关、API 能力按源计算；director fake branch 与 digital-view smoke 验证虚拟通道控制隔离 | 真实 SIP Catalog/接收端、独立权限模型和虚拟通道物理接收端画面仍待验证；物理 ONVIF 不随虚拟通道目标启用 |
| 历史时间偏移选择 | 已实现认证的 0–3600 秒偏移 API、受限 PS 导出和 10 秒浏览器预览，工作台支持最近、5、10、30、60 秒窗口。WebCodecs 与 HTTP MJPEG 均有有界路径 | ring/app/editor 范围和参数边界测试；Playwright smoke 覆盖偏移 URL、MJPEG fallback、EOF 和取消回收 | 现场设备画面与浏览器解码仍待核验，压缩存储和平台回放未实现 |
| 数字 ePTZ、数字预置位和巡航 | Web 可按 GB/RTSP/SRT/WHIP 选择输出或虚拟通道，使用 DirectorScene 裁剪图层 | digital-view-smoke 桌面/移动 DOM 覆盖目标隔离、虚拟通道作用域、调用与巡航 | v0.8.9-dev 已部署，现场未操作 | 独立数字视角 schema/资源库、跨重启巡航和真实接收端持续像素变化 |
| 主备摄像机自动切换 | Standard 已实现备用切换与周期 DESCRIBE 回主，默认 30 秒；健康检查不播放第二路媒体 | fake RTSP 覆盖探测失败期间备用持续输出、主路恢复后 IDR 回切和扩展 PTS 单调，五轮通过 | 主路 DESCRIBE 成功但 PLAY/视频故障、跨分辨率隐私遮罩和现场真实设备仍待测 |
| 画布、右侧属性、底部图层栏和动画时间轴 | 部分实现，场景画布/属性/图层条/动画播放头均有 Web 入口 | director-smoke 覆盖拖动/吸附/排序/Shift 多选/分组同步拖动/批量显隐/锁定/撤销重做/关键帧，桌面/手机已测 | 已部署但未现场编辑 | 跨层多轨画布和曲线控制、自由 PIP |
| 浏览器交互热点与烧录图层分离 | Standard 源码已实现 | config/director.go 校验数量、区域、重叠及 action target；Director editor 浏览器 smoke 覆盖场景与真实 Gateway 工作流事件 | DOM 按画布尺寸定位按钮，独立于编码 layer 数组；外部播放器不显示这些 Web 按钮 | 真实视频输出与场景/工作流动作的现场互操作待验 |
| 虚拟测试摄像机与模拟数据 | Standard 已实现受控 MJPEG test-source，支持 motion、colorbars、grid、timecode 和有界 PNG/JPEG 文件帧循环。另有仅 loopback 的 RTSP/TCP H.264 `/test/live` test-source，320×180、10 fps、无音频，Bearer/Digest，最多 4 客户端 | cmd/gateway tests 覆盖 Bearer、Digest、OPTIONS/DESCRIBE/SETUP/PLAY、连续 RTP 变化、客户端上限和关闭回收。可用于本机 RTSP 输入、浏览器、MJPEG 和弱网诊断 | 现场未启用 | 不连接真实摄像机或 GB 平台，RTSP/SIP 模拟和文件视频输入仍待扩展 |
| 变量中心和动态图层 | 有界内存 store、认证 API/Web 页面、web JSON图层变量绑定源码已实现 | store、API auth/CAS/int64/TTL/容量与变量浏览器 smoke通过；app fake asset test核对精度保留。TTL检查器与在播像素更新仍需真实 Gateway 长测 | 将配置/YAML、外部MQTT/HTTP、规则/脚本等入口接入统一执行器；多principal与持久化仍缺 |
| 方案包脱敏导入导出 | 部分，已有配置/模板导入导出 | 布局、滤镜、素材、变量、规则、录像和主题的版本化 round-trip |

## 架构治理与主动发现

| 项目 | 当前状态 | 已有证据 | 现场状态 | 下一项可验收结果 |
|---|---|---|---|---|
| 主动发现清单与提交前成本说明 | 已纳入架构文档 | 文档和固定命令可复核 | 未现场验证 | 每个新模块提交常驻/每目标/峰值成本、空闲回收、降级策略和测试证据，并按可靠性、安全、兼容、运维、数据、Web、性能功耗、测试分类审查 |
| 可靠性、安全治理、兼容协商和数据治理扩展 | 记录为 P1/P2 探索项 | 现有配置校验、回滚、诊断和权限边界可复用 | 外部依赖未验证 | 依赖评估后分别提供 fake、浏览器、跨平台和脱敏恢复证据，不能用设计代替完成 |

## 每阶段结束前的固定命令

```sh
PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go test -p 1 ./...
PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go test -p 1 -race ./...
PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go test -p 1 -tags=lite ./...
PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go test -p 1 -tags=liteweb ./...
PATH=/tmp/deva-toolchains/go1.27.5/bin:$PATH go vet -p 1 ./...
git diff --check
```

浏览器改动还要运行 `scripts/editor-smoke.cjs` 的桌面和移动视口流程。部署改动要重新生成包、检查校验和、扫描包内凭据、保留旧二进制并验证任务状态、`0.0.0.0` 监听、认证、source 帧增长和 GB 注册状态。
数字视角改动还要运行 `scripts/digital-view-smoke.cjs`，覆盖 crop preset、活动 ID、navigation/lock cancel、巡航停止和 no-crop/未分配禁用。

## Web 认证与只读访问

| 项目 | 已实现 | 本机已验证 | 现场状态 | 仍需核对 |
|---|---|---|---|---|
| 编辑账号与独立只读监控账号 | 可使用独立私有代码文件启用只读 GET 白名单；配置写入、恢复和运行时变更路由由服务端返回 403 | editor package tests 与桌面/手机 Chromium editor-smoke 覆盖两账号、只读状态视图、隐藏编辑入口、GET 状态、POST 拒绝和角色响应头 | Windows Standard 部署包含只读账号能力，但现场未配置第二个登录文件 | 现场只读登录尚未启用，仍需按受限文件配置后验证；完整 RBAC/多角色另待实现 |

## 场景导演专项

场景导演的详细合同和测试矩阵见[场景导演](scene-director.md)。本节只记录当前验收状态，不能把现有的定时 `Filter.Scenes` 或检测框 TTL 当作实时导演功能的完成证据。

| 项目 | 当前状态 | 本机证据 | 现场状态 | 仍需核对 |
| --- | --- | --- | --- | --- |
| Director scene config、trigger_alerts、trigger_schedule | 源码已实现，支持日期例外、date-only 和 DST | config/app/race 与 Chrome schedule smoke | v0.8.9-dev 已部署，现场未修改或触发场景 | camera/mute/asset/mix、现场时区/NTP 与接收端同步 |
| Director status/trigger/cancel/renew API | 源码已接入认证同源 | editor/app/race 与 fake Chrome smoke 覆盖状态/触发/取消/续期 | v0.8.9-dev 已部署，现场尚未触发导演命令 | 实际输出帧、资源和接收端连续播放 |
| set/insert/overlay/fault 模式 | 阶段一已实现 | automation/app focused tests 覆盖仲裁、到期、取消、续期、debounce、cooldown 和故障状态。高优先级胜出，平级按激活时间和 action ID，overlay 低到高绘制 | v0.8.9-dev 已部署，现场未触发 | 真实输出、弱网和现场时序 |
| 基线叠加、隐私保护和共享处理 | 共享分支、永久 mask 与 fail-closed 源码已部署 | FFmpeg 像素、活动播放热更新和遮罩恢复测试 | v0.8.9-dev 已部署，现场滤镜未触发 | 现场遮罩故障注入、关键帧连续和资源峰值 |
| 受控素材导入、图片/视频读取与预览 | Standard 受控资产 API 已部署 | asset tests、Chrome fake API/MP4 和素材编辑 smoke | 现场尚未导入素材 | Windows ffprobe/FFmpeg 峰值及目标接收端 |
| 全屏图片临时插入并恢复 | 支持 full_frame image + Director TTL | TestFullFrameImageFitsCanvasAndPreservesMasks | v0.8.9-dev 已部署，现场未触发 | 接收端连续出流、异常恢复和资源 |
| 全屏视频素材插播与恢复 | Standard full-frame video layer；Director insert + TTL 可恢复低优先级场景，音轨可选 camera、mute、asset 或 mix | TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask 与 TestSceneAudioPlayback 通过本机运动 H.264 MP4 验证像素替换、PTS、EOF 恢复、后置遮罩、音轨和 worker 回收 | v0.8.9-dev 已部署，现场未触发该输出 | 多目标持续播放、坏文件/断流、CPU/RSS/暂存盘峰值和真实音画互操作 |
| 位置/透明度/scale/rotation/crop-pan 关键帧和媒体 PTS 时间线 | text/clock/image 位置和透明度、image 有界缩放/旋转、crop 固定大小平移、每轨 offset 与共享时间轴已实现；同一活跃 rendition 的 encoder 重启和输入恢复延续动画相位 | FFmpeg encode/decode/race 覆盖低 FPS、循环、缓动、回绕、裁剪平移、图片变换、worker 重启相位连续、PTS/DTS、尺寸、alpha、mask；Chrome smoke 覆盖变换控制、500 ms offset 和共享播放头 | v0.8.9-dev 已部署，现场未编辑动画；曲线与组合输出仍未在现场验证 | 曲线控制、全层输出预览、低配资源专项和现场接收端连续性 |
| HTTP API、MQTT、告警、调度、受限脚本 | HTTP/MQTT、版本化 DAG、白名单 DSL、条件、自动触发、重试/去重/防抖、单步调试和隔离回放已实现；RabbitMQ/WebSocket/工业来源由可选外置 adapter 提供 | automation/editor race 与 workflow-smoke 覆盖动作、版本恢复、触发、防抖、隔离回放、HTTP 输入和桌面/移动；telemetry fake 集成覆盖 RabbitMQ/WebSocket/Modbus/OPC UA/串口/CAN/模型数据 | 外置 adapter 与现场 broker/设备尚未安装验证 | 多租户 RBAC、通用语言独立 sandbox、真 broker/工业硬件/模型互操作 |
| Director camera/mute、素材音频和混音 | 四种场景音频策略均已实现 | `TestSceneAudioPlayback` 覆盖 camera、mute、asset、mix、素材 EOF、PTS、补静音、遮罩和 worker 回收 | 未做真实 GB/RTSP 接收端音画验收 | 多轨素材音频、混音策略在多场景切换下的长期时序和低配资源成本 |
| Web 场景工作区、资产、日历、动画与数字视角 | Canvas/属性/图层、实时与草稿预览、原画对照、素材导入/删除、日历计划、crop preset、虚拟通道绑定和页面内巡航均有入口 | Director live Gateway/Chrome fake RTSP smoke 检查持续解码像素、热更新、遮罩和请求回收；Director UI smoke 覆盖 16 类图层、日历字段、图片/合成 MP4、多选/撤销和动画；digital-view smoke 覆盖虚拟通道和巡航 | Windows v0.8.9-dev 已部署；现场未编辑或调用数字视角 | 虚拟通道真实接收端画面、持久巡航、独立视角 schema 和 RBAC |
| 资源预算和 fail-closed | 部分 | active playback fake FFmpeg 像素测试，输入 fail-closed 和 filter limiter 单测 | v0.8.2-diagnostics filter FPS 建议；现场配置未触发滤镜/场景，不代表遮罩现场验证 | 4K实际输出、CPU/RSS与遮罩故障注入 |

Windows 当前部署版本为 v0.8.9-dev Standard，最新本机源码包已部署并通过任务、Web、输入帧和目标注册健康门禁。计划任务含 Boot trigger 且 Enabled/Running。现场未触发 Director、滤镜切换或素材插播。用户提供的 FLV 短样本已由 FFmpeg 解码出持续变化的 H.264 帧，Chrome 直接打开该 FLV 会下载而不显示。平台网页播放器连续渲染仍需单独验收。
