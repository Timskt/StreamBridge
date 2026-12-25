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
| H.264/H.265 原画 | 是 | H.264/H.265 PS、RTSP、WHIP、SRT fake 对端 | Windows 当前输入状态以现场诊断为准 | 浏览器及平台对 HEVC 的实际解码 |
| G.711 A-law/μ-law 原画 | 是 | GB/RTSP/WHIP 测试，SRT PCMA/PCMU 私有映射测试 | Windows camera-119 输入为 streaming；target-119 为 registered | 真实平台注册/播放以及 SRT 接收端是否识别私有音轨 |
| 拼接 `audio_source` G.711 passthrough | 是，单一选中来源可 passthrough A/U-law；空值静音；不混音 | `TestLiveMixedGrid` + 3 个 audio 专项，含共享 join 时钟 PTS、PS 时间戳、payload ownership、乱序 drop、recovery | 未部署，未在现场接收端验收 | GB/RTSP 接收器音画解码和低帧率长期同步 |
| WHIP H.264/H.265 + 8 kHz 单声道 G.711 | 是 | fake HTTP/ICE peer 覆盖四种组合 | 未连接真实 WHIP 服务 | 外部 WHIP 服务、NAT/TURN 和终端解码 |
| SRT H.264/H.265 + G.711 | 是 | fake SRT 接收端和 PMT/PES 校验 | 未连接真实 SRT 接收端 | 接收端对 `G711` registration 的兼容性 |
| RTSP 输出、主动发布和鉴权 | 是 | fake RTSP peer 与多读者测试 | 未在现场做外部 RTSP 互操作 | 现场接收器兼容性 |

## SIP、会话与恢复

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| REGISTER、Digest、续期、423/Min-Expires、Keepalive | 是 | fake SIP 注册和续期测试 | Windows v0.7.3-dev target-119 为 `registered`，续期已能从状态接口观察 | 真实平台认证故障原因、复杂认证和连续注册租约 |
| INVITE/ACK/BYE/CANCEL、Dialog、ACK 超时 | 是 | fake SIP 事务与会话测试 | 现场当前无活动点播时不主动触发 | 真实平台 BYE/CANCEL 组合 |
| Catalog 与 PTZ 边界 | 是 | fake MESSAGE/XML/ONVIF 测试 | 未向真实摄像机发送 PTZ | 真实 ONVIF 只读能力查询需单独授权 |
| 视频丢包、关键帧恢复、音频独立丢包 | 是 | RTSP recovery、弱网和 SRT 测试 | 现场被动观察 source 状态 | 现场弱网长测 |
| 在播配置热更新与隐私遮罩 fail-closed | 是 | app 级 FFmpeg 编解码像素测试，保持活动订阅 | 未在现场修改滤镜 | 现场实际滤镜负载和长 GOP |

## Web 工作台与用户体验

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| 局域网 HTTP 预览回退 | 是，MJPEG 兼容路径 | Playwright 验证认证、停止、重开、持续变化帧 | Windows `0.0.0.0:18080`、页面和认证已检查 | 现场浏览器实际视频解码仍需用户点播后核验 |
| WebCodecs 预览 | 是 | Playwright 及预览分帧测试 | 页面可访问 | 浏览器/显卡对 HEVC 的差异 |
| 实时预览、属性面板、图层编辑、排序、锁定、撤销重做 | 是 | 桌面和移动 Playwright 冒烟通过，窄屏画布宽度匹配 | v0.7.3-dev 已部署，现场尚未执行编辑操作 | 继续根据现场截图收敛密度和间距 |
| 编辑时原画/效果实时对照及确认后应用 | 当前已有源预览、滤镜配置和场景编辑，但未形成同画面原画与草稿效果并排/滑动对照及独立的编辑预览状态，不能据此称为完整实时效果编辑 | 待补 fake 连续源、滤镜分支真实编码解码、同帧/关联帧对照和 Playwright 参数交互验收 | Windows 已部署版本尚未验证该工作流 | 草稿编辑需实时更新独立预览，正式目标保持已应用效果；应用后按关键帧安全切换；遮罩 fail-closed；预览离页释放并记录延迟/帧间隔/资源开销 |
| 滤镜模板、原画分配、导入导出、隐私模板 | 是 | 逐图层和模板导入导出测试 | 文案与构建同步 | 现场实际滤镜效果和资源预算 |
| 状态、诊断、资源指标和历史恢复 | 是 | API、历史、资源测试 | Windows v0.7.3-dev 页面 200、未认证 API 401、认证 API 200；来源 camera-119 为 streaming 且帧数持续增长，GB target-119 为 registered | 现场长时间趋势、平台点播和浏览器解码仍需核对 |
| 健康评分与分段诊断 | 已实现评分和现有输入/目标告警汇总；`/api/health` 额外返回运行时间、评分和脱敏来源/目标摘要 | status/metrics/health 单测覆盖运行、重试、停帧、注册状态、备用源和缺失采样器 | Windows 状态接口可读，认证 `/api/health` 可返回运行摘要 | 现场故障演练、评分变化与平台/浏览器接收端证据关联 |
| 主题、品牌 Logo/名称、完整场景工作台 | 品牌配置和编辑入口已加入源码 | 真实浏览器品牌/主题 smoke、自动化页面 smoke 通过 | Windows v0.7.3-dev 已部署，0.0.0.0:18080 可访问，workflow.js 和 /api/workflow 返回 200；现场尚未执行编辑操作验收 | Logo 现场素材、Web/API 配置一致性、可访问性与低端手机体验 |

## 低配资源与稳定性

| 项目 | 已实现 | 本机已验证 | 现场已验证 | 仍需核对 |
|---|---|---|---|---|
| Standard/Lite/Lite-Web 构建分层 | 是 | 最新三 edition 全量 race 测试通过，18 份 6 平台包本机校验通过，归档为 v0.7.6-dev | v0.7.3-dev Standard 已部署 Windows，v0.7.6-dev 未部署，Lite/Lite-Web 仅本机验证 | ARM 真机功耗与容量基准 |
| PS/队列缓冲有界、慢目标隔离 | 是 | 队列、重连和泄漏测试 | 现场无队列告警样本 | 弱网和大关键帧现场样本 |
| Go heap、runtime sys、RSS、句柄、goroutine 采样 | 是 | 200 次 fake 点播 soak 无单调增长 | Windows 10 分钟被动采样完成 | 30 分钟及带真实点播的现场样本 |
| PrivateBytes/私有页、GC、线程、socket 与网络资源趋势 | 部分，按平台提供可低成本读取的字段 | Linux fake 采样和 Windows 进程计数器回归 | 现场当前已读工作集、句柄、Go heap、runtime sys | 30–60 分钟组合点播、预览、滤镜和重连样本；无等价平台字段需明确记录 |
| FFmpeg 子进程回收 | 是 | 预览取消和热更新测试 | 10 分钟采样观察到最多 1 个子进程 | 需在真实滤镜切换中继续确认 |
| 播放质量验收 | 部分 | fake 流程检查实际帧变化、首帧后持续输出、PTS/DTS、音频包和队列 | 现场 v0.7.3-dev 已确认输入帧增长和目标 registered，未确认平台播放器解码 | 需在真实平台/浏览器链路记录 profile、位深、音画同步、最长停顿和连接回收 |
| 资源优先级与降级 | 部分 | 核心 GB、录像、RTSP、预览的有界队列和 FFmpeg 并发限制 | 现场资源字段可读 | 缺少按优先级自动降级缩略图/低优先级分支的完整验收 |
| Windows 自启动、回退和 Web 监听 | 有旧 Windows service/task 部署流程和 v0.6 中间版历史记录 | Windows update path normalization 单测与 amd64 cross compile 通过 | 最新升级检查回滚；主地址仍可达且认证生效，但进程版本和 task 自启动状态当前不可读 | 要在可控认证环境完成本机更新、启动/回退/状态核验；不能从旧版页面 200 推断新版部署 |
| 分层资源预算与峰值门槛 | 已定义起始预算 | 本机基准、4K/低帧率、弱网和重复点播已有部分数据 | Windows 10 分钟被动采样完成 | 以同一基准机复测冷启动/空闲、每路输入、每个目标、预览、滤镜、拼接和录像的 CPU、RSS/PrivateBytes、Go heap、延迟、带宽和峰值 |
| 池化、最少复制、有界队列和背压可观测性 | 部分，PS 复用与慢目标隔离已实现 | PS buffer、队列、关键帧恢复和弱网 fake 测试 | 已观察输入帧增长 | 队列字节/帧数/年龄、关键帧等待、编码排队、释放原因和大关键帧策略的现场长测 |
| 性能工程护栏与功耗/热稳定性 | 已写入架构规则 | allocs/op、CPU、RSS、首帧和 soak 命令已存在 | 未做现场温升/功耗测量 | ARM/ARMv7、Windows、Linux 长测，记录温升、降频、功耗（可测时）和持续帧间隔 |

## 后续媒体与自动化清单

这些项目已经纳入总目标，但当前版本不能标记为已实现。每次阶段结束都要重新检查，不能用设计文档代替功能验收。

| 项目 | 当前状态 | 下一项可验收结果 |
|---|---|---|
| 同源多时间点画面与有界压缩环形缓存 | 有界编码访问单元历史缓存已实现，默认关闭。认证索引、PS 导出和关键帧对齐的 10 秒浏览器预览可设置 0–3600 秒历史偏移。WebCodecs 使用帧记录，HTTP LAN 使用有界 FFmpeg/MJPEG 兼容路径 | ring/app/editor tests 覆盖关键帧对齐、窗口截止、复制前预算、认证、并发和格式边界。浏览器 smoke 覆盖偏移 URL、MJPEG fallback 和历史片段 EOF | 现场设备画面与浏览器解码仍待核验。平台回放、压缩存储、断流恢复和虚拟通道仍未实现 |
| 高分辨率源框选多个虚拟通道 | 源级虚拟通道第一阶段已实现。`source#channel` 复用同一 RTSP Fanout，按有界 crop variant 输出，支持独立 ID、区域、输出尺寸和滤镜绑定。认证 `GET /api/virtual-channels` 返回每个来源的 channel 条目和能力矩阵，明确独立 GB Catalog/target/录像为 false | config/app/editor tests 覆盖校验、crop filter、状态、source#channel 订阅和认证 API | 尚未有独立 GB SIP Catalog、录像、权限、数字 ePTZ 预置/巡航；当前不重复拉 RTSP，但完整接收端互操作待验证 |
| 历史时间偏移选择 | 已实现认证的 0–3600 秒偏移 API、受限 PS 导出和 10 秒浏览器预览，工作台支持最近、5、10、30、60 秒窗口。WebCodecs 与 HTTP MJPEG 均有有界路径 | ring/app/editor 范围和参数边界测试；Playwright smoke 覆盖偏移 URL、MJPEG fallback、EOF 和取消回收 | 现场设备画面与浏览器解码仍待核验，压缩存储和平台回放未实现 |
| 数字 ePTZ、数字预置位和巡航 | 部分，Web panel 复用 DirectorScene crop layers | Chrome fake smoke 通过 wide/tele set、5秒巡航、停止、路由重开 same-ID 取消、锁定取消；物理 ONVIF path未调用 | 未部署 | 独立每输出视角对象、时间偏移预置、持久定时巡航与输出真实像素变化 |
| 主备摄像机自动切换 | 部分，已有备用 URL 重连 | 主备切换时序、输出连续性、回切和隐私遮罩安全测试 |
| 画布、右侧属性、底部图层栏和动画时间轴 | 部分，已有图层编辑器 | 拖拽吸附、对齐、分组、动画、场景过渡和响应式截图验收 |
| 浏览器交互热点与烧录图层分离 | 未实现 | 同一场景中分别验证浏览器点击行为和视频像素输出 |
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

## 场景导演专项

场景导演的详细合同和测试矩阵见[场景导演](scene-director.md)。本节只记录当前验收状态，不能把现有的定时 `Filter.Scenes` 或检测框 TTL 当作实时导演功能的完成证据。

| 项目 | 当前状态 | 本机证据 | 现场状态 | 仍需核对 |
| --- | --- | --- | --- | --- |
| Director scene config、`trigger_alerts`、`trigger_schedule` | 源码已实现。Schedule 支持 include/exclude dates、date-only 和 DST local wall clock | config/app/race 覆盖日期校验、重叠拒绝、weekly/date union、overnight、Spring gap/Fall repeat；Chrome smoke 保存 include/exclude | v0.7.3-dev 已部署，现场未触发 | `camera`/`mute` 仍是导演滤镜音频策略，不包含素材音轨混音。现场系统时区/NTP 和目标接收画面待测 |
| `POST /api/director` 的 `status`、`trigger`、`cancel`、`renew` | 源码已接入 | `internal/editor/director.go`/app认证同源，标准/race tests和fake Chrome覆盖 | v0.7.3-dev 已部署，现场未触发 | 实际触发后的接收端连续播放与资源长测 |
| `set`、`insert`、`overlay`、`fault` 模式 | 阶段一已实现 | automation/app focused tests 覆盖仲裁、到期、取消、续期、debounce、cooldown 和故障状态。高优先级胜出，平级按激活时间和 action ID，overlay 低到高绘制 | 未部署 | 真实输出、弱网和现场时序 |
| 基线叠加、隐私保护和共享处理 | 源码已实现，专项资源待测 | active playback FFmpeg像素核对mask/恢复/fanout。full-frame image视觉测试覆盖contain黑边、PNG alpha、摄像素替换和后置mask | v0.7.3-dev 已部署，现场未触发 | 真实接收端关键帧连续、停顿/恢复、遮罩错误和资源样本 |
| 受控素材导入、图片/视频读取与预览 | 源码已实现，浏览器 smoke通过 | assets/editor测试覆盖类型校验、无覆盖原子导入、失败清理、并发/容量、视频probe与Range/HEAD；Chrome fake API上传PNG并解码本机合成H.264 MP4首帧。滤镜页可按文件名 probe 后选入视频图层 | v0.7.3-dev 已本机构建和校验，Windows v0.7.3-dev 已部署，素材功能未现场验收。Windows ffprobe资源峰值、HEVC profile 与现场输出解码待验 | Standard 网关全屏视频输出已有独立 fake FFmpeg visual test，不代表 Director 活动会话、多目标输出与真实接收端 |
| 全屏图片临时插入并恢复 | 后端支持全幅 image + Director TTL模式 | `TestFullFrameImageFitsCanvasAndPreservesMasks` 解码验证像素替换、contain、透明和遮罩顺序 | 已部署，现场未触发 | 连续接收端、素材异常和缺源恢复 |
| 全屏视频素材插播与恢复 | Standard full-frame video layer；Director `insert` + TTL 到期可恢复低优先级场景 | `TestFullFrameVideoSceneExpiresBackToCameraAndRetainsMask` 用本机生成运动 H.264 MP4 验证素材实帧替换、PTS 连续、EOF 恢复摄像机和后置遮罩。`TestVideoSceneGraphMapsMixedMediaInputsInLayerOrder` 验证 image/video/image 输入索引。URL/未知扩展/多视频输入配置拒绝 | v0.7.3-dev 18 包本机校验；Windows v0.7.3-dev 已部署，现场未触发 | 多目标持续输出、坏文件/断流、CPU/RSS/暂存盘峰值及真实接收端。素材音轨/混音未实现 |
| 位置/透明度关键帧和媒体PTS时间线 | text/clock/image后端与编辑控件已接入源码 | Filter visual/race覆盖low FPS/loops/ease/wrap/crop/rotate/尺寸变化/alpha/隐私。worker重启相位回到首帧 | 已部署，现场未触发 | 本轮浏览器smoke、播放头/逐帧/曲线交互和跨worker相位连续 |
| HTTP API、MQTT、告警、调度、受限脚本 | API/MQTT/alert/schedule已实现，脚本未实现 | app/config schedule race覆盖manual cancel/cooldown retry/conflict limit/cross-midnight；fake MQTT tests通过 | 已部署，现场未触发 | 脚本沙箱、来源权限、重试审计和资源上限 |
| Director camera/mute、素材音频和混音 | `camera`/`mute` 有实现；素材音轨播放/混音未实现 | app pixel/output variant tests；拼接音频单源 G.711 passthrough 有独立回归，不等同 Director 素材音轨 | 已部署，素材音轨/混音未现场验收 | Director 场景媒体素材音频、混音/ducking、切换同步和接收端验收 |
| Web 场景工作区、资产、日历、动画与数字视角 | Canvas/属性/图层、素材导入/删除/浏览器视频预览、calendar schedule、crop preset 和页面内巡航已接源码 | Chrome smoke覆盖15类图层、date include/exclude、digital wide/tele/cancel/cruise、PNG上传、合成 H.264 MP4 首帧解码、播放/暂停/逐帧/scrub、390px无横向溢出、preview session回收，edit_preview_triggers=0 | Windows v0.7.3-dev 已更新，现场交互和输出仍待验收 | 本地视频浏览器首帧不证明网关输出；完整动画曲线/多轨、独立 per-output preset 存储、接收端画面和低配资源成本仍缺 |
| 资源预算和 fail-closed | 阶段一复用现有共享分支，专项证据待补 | 真实 Chrome 集成期间同一源实际拉流 1 次、RTSP 输出 111/111 个访问单元解码且持续变化，最大间隔 605 ms；尚无长时导演专项 CPU、RSS/PrivateBytes、Go heap、FFmpeg 样本 | 已部署，现场资源和故障注入未验收 | 慢目标隔离、内存上限、隐私故障、首帧、延迟和长期趋势 |

此前 Director 阶段一曾随旧 Standard 构建部署。本轮场景 schedule、full-frame image/video、keyframe、assets、variables、branding 和 workflow 已随 v0.7.3-dev Standard 部署到 Windows，计划任务 Running，Web 绑定 0.0.0.0:18080，页面和认证 API 已核验，来源 camera-119 streaming、GB target-119 registered。尚未在真实平台触发点播、验证浏览器解码或运行素材/场景输出。fake SIP/RTP/RTSP/FFmpeg与浏览器证据只覆盖标注的本机路径。
