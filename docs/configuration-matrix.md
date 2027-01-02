# 配置字段、工作台和版本核对

从已有文件开始时，先在「配置工具 → 预览变更」核对字段路径，再运行「试运行检查」。前者比较补全默认值后的配置，后者还解析当前进程的环境变量、检查版本能力和所需素材。点击「保存配置」写入磁盘，随网关启动的工作台另有「应用配置」。配置变更需要重启时，先按提示重启，再核对运行状态和接收端播放。[部署与运维](operations.md) · [协议矩阵](protocol-matrix.md)

## 版本与入口

**通用** 表示 Standard 和 Lite-Web 均提供表单，Lite 使用同一套 YAML 字段和命令行校验。**专属** 表示需 Standard 才能运行。**保留** 表示可随完整配置往返，当前页面受条件限制或该版没有对应执行能力。Lite 的 `edit` 会明确提示改用带工作台的版本。

| YAML 路径 | 字段 | 版本和页面 | 校验、默认值及条件 |
|---|---|---|---|
| 顶层 | `schema_version` | 服务端迁移 | 无版本按 v1 解读，工作台保存写当前版本。未来版本、未知 YAML 字段和多文档输入会被拒绝 |
| 顶层 | `rtsp_listen` | 通用 · 网络与日志 | 有拉流路径时默认 `127.0.0.1:8554`。仅主动发布可留空。监听变化需重启 |
| `sip` | `listen_address advertised_ip rtp_listen_ip rtp_port_min rtp_port_max` | 通用 · 网络与日志 | 有 GB 才校验 SIP。新建文件预填本机监听，已有文件缺省为 `0.0.0.0:5060`。监听地址不能推导单播 IPv4 时需填通告地址。RTP 端口 1024–65535，默认 30000–30100。更改 SIP 或增删最后一类 GB 服务需重启 |
| 顶层 | `memory_limit_mib max_procs log_level` | 通用 · 资源与日志 | 内存预算 0 或 32–1048576 MiB，Go 并行度 0–256。0 沿用运行环境。两项需重启。日志默认 `info`，可选 `debug warn error`，可热更新 |
| 顶层 | `filter_max_workers filter_cpu_limit_percent` | 专属 · 资源与日志 | 编码槽数 0–256，CPU 门槛 0–100，0 关闭限制。需重启。Lite 和 Lite-Web 可保留编码槽数，非零 CPU 门槛会被拒绝。CPU 门槛依赖 Linux 或 Windows |
| `sources[]` | `id disabled url backup_url rtsp_transport rtsp_listen_ip keyframe_request` | 通用 · 输入与重连 | 直连源支持 RTSP / RTSPS。传输 `auto tcp udp`，请求 `off auto pli fir`。主备地址脱敏，备用地址可显式移除。停用保留配置 |
| `sources[]` | `on_demand idle_timeout_seconds read_timeout_seconds primary_probe_seconds` | 通用 · 输入与重连 | 勾选按需时显示空闲等待，有备路时显示主路探测。等待和读超时各默认 10 秒，范围 1–3600。探测默认 30 秒，范围 5–3600。隐藏参数保留。只供派生源使用的输入按运行时需求启动 |
| `sources[].reconnect` | `min_seconds max_seconds` | 通用 · 输入与重连 | 默认 2 与 30 秒，上限 3600，最长间隔至少等于最短。派生时长不写盘 |
| `sources[]` | `queue_size queue_max_kib queue_max_ms max_sessions ps_mux_rate_kbps` | 通用 · 队列与会话 | 默认 64 帧、2048 KiB、500 ms。上限依次为 1024、1048576、60000。会话数 0–65535，复用速率 0–1677721。0 使用对应默认策略。队列和大帧实测见[架构](architecture.md) |
| `sources[].history` | `enabled seconds max_mib max_frames` | 通用 · 事故上下文历史 | 默认关闭，启用后必填 1–3600 秒、1–1024 MiB、1–100000 帧。关闭时删除整组限制。内存索引与录像独立 |
| `sources[].targets[]` | `id disabled playback_paused server server_id domain media_ips` | 通用 · GB28181 目标 | 暂停点播仍注册并提供目录。停用平台会注销。媒体地址只填确认过的单播 IPv4，空列表仅允许信令服务器地址 |
| 同上 | `device_id channel_id name registration_id username password register_expires_seconds keepalive_seconds stream_mode` | 通用 · 设备与通道、注册与认证 | 注册 ID 默认设备 ID，名称默认通道 ID。认证身份单独配置。同注册服务器校验身份冲突。注册期默认 3600 秒，心跳 60 秒。`auto` 等关键帧，`main` 就绪后发送，首个关键帧前可能花屏 |
| `targets[].schedule` | `time_zone start end days include_dates exclude_dates` | 通用 · 注册时段 | 直连和虚拟 GB 均支持。IANA 时区，半开时段，跨午夜按开始日算。至少有一个星期或额外日期。两类日期各最多 64 条且不能重叠 |
| `targets[]` | `filter virtual_channels` | 专属 · 通道与附加目录 | 绑定模板和共享 Catalog。独立虚拟 GB 目标继承裁剪分支，禁止再选第二个滤镜或嵌套目录 |
| `sources[].rtsp_outputs[]` | `id disabled path publish_url username password filter` | 通用 · RTSP 输出，`filter` 专属 | 本地路径必填独立账号和密码。主动发布可单独填写账号，或使用含账号的发布地址。两类地址二选一。仅主动发布可设 ID，跨源同协议唯一。Lite-Web 可编辑发布 ID |
| `sources[].srt_outputs[]`、`sources[].whip_outputs[]` | `id disabled url filter` | 专属 · SRT / WHIP 输出 | 同协议内 ID 唯一。地址留空保留已有值，永久移除须点「删除输出」并确认。Lite 和 Lite-Web 运行时即使条目停用也拒绝这一配置 |
| `sources[].virtual_channels[]` | `id name channel_id disabled x y width height output_width output_height filter recording rtsp_outputs targets` | 专属 · 虚拟通道 | 裁剪尺寸和坐标要求偶数。独立 GB 目标可编辑媒体 IPv4、点播起始方式和通道名称。名称留空沿用虚拟通道名称或通道 ID。独立 RTSP 可配置发布 ID 和鉴权 |
| `webhook`、`webhooks[]` | `id disabled endpoint secret timeout_seconds queue_size max_retries workflow_events` | 通用 · 消息与告警，工作流通知专属 | 主、附加合计最多 8 个。ID 唯一，工作流通知开启时必填。Lite-Web 可编辑接收方 ID 并保留已有通知选择。超时默认 5 秒，队列 64，重试 0–3 次。删除主地址与删除签名密钥是两个独立操作。需重启 |
| `mqtt`、`mqtt_clients[]` | `disabled broker client_id username password topic_prefix keepalive_seconds` | 专属 · 消息与告警 | 允许 1 个主客户端和最多 8 个附加客户端。各自可显式移除账号和密码。附加客户端移除整项时删除连接。已暂停的合法配置可由 Lite 系列保留。需重启 |
| 同上 | `recording_triggers scene_triggers workflow_account workflow_ids workflow_rate publish_only publish_triggers gb_playback_triggers workflow_publish variable_inputs` | 专属 · MQTT 权限 | `workflow_publish[]` 包含 `id topic`，`variable_inputs[]` 包含 `id namespace key type ttl_seconds`。触发权限、消费配额和服务账号见[工作流](workflows.md) |
| `branding` | `name accent theme density login_name login_title login_description logo_file login_logo_file` | 通用 · 品牌与外观，图片选择和上传专属 | 两个登录前公开的文字区域与工作台名称独立。Lite-Web 保留图片文件名，使用默认标识。Lite 无工作台，品牌字段可随 YAML 迁移 |
| 顶层 | `variable_namespaces variable_persistence workflow_set_file workflow_set` | 专属 · 自动化与数据、工作流 | 内联工作流仅在配置 DTO 标记 `workflow_set_inline`，正文另走工作流部署接口。Lite 系列拒绝自定义命名空间、启用持久化和工作流部署，允许保留显式关闭持久化 |
| 顶层 | `asset_versions filters` | 专属 · 素材、滤镜 | 本地素材版本由服务端保留，脱敏导出剔除版本历史。具体字段见下表 |
| `digital_presets[]` | `id name x y width height` | 保留 · 数字视角 | 最多 128 项。三版检查偶数像素几何。Standard 可在[视角库](digital-view.md#在不同输出间复用视角)管理和复制到独占模板 |
| `digital_cruises[]` | `source filter presets interval_seconds enabled` | 专属 · 数字视角 | 最多 128 条。按来源与模板定位，虚拟通道使用 `来源#通道`。站点为模板的裁剪场景 ID，间隔 5–3600 秒 |
| `sources[]` | `onvif composite virtual_source recording` | 专属 · 控制、拼接、虚拟直播、录像 | 本表核对容器位置，深层选项与实机、媒体验收分别记录。物理云台须独立授权 |

## Standard 嵌套配置

从上表的容器进入相应页面。下表按用途列出子对象，复用的图层、日历、条件和录像配置各列一次。

### 输入、录像与拼接

| YAML 位置 | 字段 | 工作台操作和约束 |
|---|---|---|
| `sources[].onvif` | `endpoint web_control username password profile_token request_timeout_seconds move_watchdog_seconds speed_scale` | [云台控制](web-ptz.md)使用独立凭据。仅在明确开启网页控制后提供运动按钮。 |
| `sources[].recording`、`virtual_channels[].recording` | `disabled directory loop_segment_seconds pre_event_seconds post_event_seconds ring_max_mib max_mib max_files retention_hours` | [本地录像](operations.md#本地循环与事件录像)支持循环、事件或两者并用。停用保留原目录、时长和配额。 |
| `sources[].composite` | `sources audio_source tile_transforms layout columns width height fps bitrate_kbps` | [多画格](composite.md)按输入顺序匹配画格。音轨取指定来源，留空静音。 |
| `tile_transforms[]` | `crop_x_percent crop_y_percent crop_width_percent crop_height_percent scale_percent rotation mirror_horizontal mirror_vertical brightness contrast saturation delay_seconds privacy_masks` | 裁剪和遮罩使用输入画面坐标。相同来源和延迟共享解码。 |
| 自由布局位置、`privacy_masks[]` | `x_percent y_percent width_percent height_percent` | 位置字段直接写入画格，掩码区域是独立矩形。宽高、位置均按百分比。 |

### 虚拟直播和受控素材

| YAML 位置 | 字段 | 工作台操作和约束 |
|---|---|---|
| `sources[].virtual_source` | `file signal background video_mode video_codec start_ms duration_ms playlist order seed clock persist_progress start_at end_action end_file end_source end_filter backup_file fit audio fps width height bitrate_kbps` | [频道](virtual-live.md)可用信号、受控文件或节目单。续播进度只适用于暂停和逻辑推进时钟。 |
| `playlist[]` | `file source filter variables condition start_ms duration_ms repeat weight speed_pct volume_pct fade_in_ms fade_out_ms crop rotate mirror valid_from valid_until schedule rate_limit disabled` | 选择文件或直播源。文件镜头可修剪，时段、条件和频控共同决定可播放性。 |
| `playlist[].crop` | `x y width height` | 在素材显示方向修正后按像素裁剪，随后执行条目旋转、镜像和画幅适配。 |
| `playlist[].rate_limit` | `starts window_seconds` | 滚动窗口按开始次数限频。窗口最长一天，最多 100 次。 |
| `asset_versions[]` | `id current previous` | [素材库](operations.md#受控素材目录)按文件版本管理当前素材和历史。该表由服务端保存。 |
| `current`、`previous[]` | `file sha256` | 文件名和内容摘要共同校验版本。历史版本只随当前实例保留。 |

### 模板、场景与时间线

| YAML 位置 | 字段 | 工作台操作和约束 |
|---|---|---|
| `filters[]` | `enhancement appearance id encoder width height fps bitrate_kbps vaapi_qp gop mute placeholder_seconds layers scenes director_scenes output_motions` | [滤镜模板](filter-processing.md)按来源和模板共享编码，按图层顺序处理，最后缩放。 |
| `scenes[]` | `schedule layers` | 定时场景使用上表的日历字段，在常驻层之后叠加。 |
| `director_scenes[]` | `appearance id name audio priority cooldown_ms debounce_ms trigger_alerts trigger_schedule layers hotspots` | [场景导演](scene-director.md)支持触发和抢占。场景热点用于页面交互。 |
| `hotspots[]` | `id label x_percent y_percent width_percent height_percent action target_scene workflow_node_id` | 位置为百分比。动作目标由场景或工作流节点标识。 |
| `layers[]` | `appearance type audio group disabled full_frame x y x_percent y_percent anchor opacity keyframes font width height text file data widget color size angle brightness contrast saturation` | 图层类型决定可用属性。同一轴的位置在像素、百分比之间选一种。 |
| `layers[].data` | `field variable prefix suffix min max` | 叠加运行字段或变量值，可指定前后缀和范围。 |
| `layers[].widget` | `kind variable text title unit min max refresh_ms` | [数据组件](canvas-widgets.md)按类型选用固定文字或变量。 |
| `layers[].keyframes` | `offset_ms loops frames` | 起点偏移与循环次数应用到整条轨道。 |
| `keyframes.frames[]` | `at_ms x y opacity scale rotation ease bezier` | 关键帧的时间相对于本轨起点，以毫秒计。 |
| `frames[].bezier` | `x1 x2 y1 y2` | 自定义缓动曲线的两个控制点。 |
| `output_motions[]` | `id name track` | [输出运镜](digital-view.md#将运镜应用到输出)显式启动，需单独绑定的输出。 |
| `output_motions[].track` | `version frames` | 轨迹独立版本，保存时校验帧序列。 |
| `track.frames[]` | `at_ms x y zoom` | 媒体时间、视角中心和倍率。 |

### 出现规则和画质

| YAML 位置 | 字段 | 工作台操作和约束 |
|---|---|---|
| `appearance` | `id mode live_duration after_rule start_at calendar interval_seconds min_interval_seconds max_interval_seconds variable event duration_seconds playback repeat cooldown_ms debounce_ms persist_history` | [出现规则](scene-director.md)可放在模板、支持的图层或导演场景，模式决定有效字段。 |
| `appearance.live_duration` | `output after_seconds repeat interval_seconds max_runs continuity restart` | 统计直播时长，可按指定输出计算，重启、断流分别设定处理方式。 |
| `live_duration.output` | `protocol id` | 用协议和输出 ID 或 RTSP 路径标识发送端。 |
| `appearance.variable`、`playlist[].condition` | `key operator value all any not` | [组合条件](appearance-conditions.md)支持比较、全部、任一及取反。 |
| `filters[].enhancement` | `mode strength gamma contrast shadows highlights saturation warmth auto_color denoise detail dehaze deblock stabilize model sample_seconds locked override_until reference reference_file baseline persist_baseline alert_below zones regions environment environments` | [画质增强](adaptive-image-enhancement.md)可选测光、参考、环境输入和局部调整。 |
| `enhancement.zones[]` | `x y width height action strength feather` | 在图层与遮罩之前处理。羽化按区域短边百分比计算。 |
| `enhancement.regions[]` | `x y width height exclude` | 相对原始输入画面定义测光范围，排除区域优先。 |
| `enhancement.environment`、`environments[]` | `variable kind` | 按类型指定提供环境读数的变量。 |

## 保存与兼容规则

- 工作台读取原始 YAML。敏感字段只有完整的环境变量引用能作为字面值返回。其余已保存的 URL、账号、密码、密钥以空值和 `_stored` 标记返回。`_key` 绑定当前修订内的原条目，调整顺序后仍按原条目恢复凭据。修订过期返回 409。模板导出会把敏感值换成完整引用。
- `POST /api/save` 使用当前 `revision` 和完整 `config`。请从 `GET /api/config` 回读后编辑。旧客户端漏发整个 `mqtt`、`webhook` 或附加列表、已有源的 GB / RTSP / SRT / WHIP 输出、虚拟通道、虚拟通道目标或 Catalog 关联时，保留原设置。显式空数组 `[]` 删除列表。输出和附加 MQTT 的显式 `null` 也删除列表。附加 Webhook 延续旧约定，`null` 保留，`[]` 清空。
- 省略 `branding`、`filters`、`digital_presets`、`digital_cruises`、来源的 `onvif` 或来源和虚拟通道的 `recording` 时保留原配置。要清空品牌、ONVIF 或录像，传入空对象 `{}`。要清空模板、视角库或巡航，传入空数组 `[]`。`history` 沿用完整来源表单的语义，关闭历史时移除该字段。
- 已有输出和虚拟通道漏发 `filter` 或发送 `null` 时保留绑定，显式 `""` 才解除绑定。缺少依赖模板仍由配置校验拒绝。旧接口的 SRT / WHIP `_clear: ["url"]` 会删除对应输出，Web 只提供带确认的删除整项操作。
- Lite-Web 以 `edit` 打开带 Standard 输出的现有模板，可离线编辑通用项。`requires_standard` 会出现在配置、校验、预览、保存、导入和历史结果中，界面显示「运行需 Standard」。试运行、随网关启动的校验与保存、在线导入会拒绝不兼容模板。自定义变量和工作流仍执行各自的部署校验。
- 只读账号可读取脱敏配置。修改、导出、配置差异、试运行和回滚要求编辑权限及同源请求。带画面授权的监看账号另走裁剪后的接口。

## 可复测范围

`TestConfigurationMatrixFields` 逐项核对 50 个 Go 结构的 440 个命名 YAML 标签及对应的编辑接口字段，包含容器和在不同结构中重复使用的字段名。拼接画格内联矩形的字段只在矩形类型中计数。服务端管理的版本、素材历史和另走工作流接口的图定义单独检查。新增、删除或改名时核对 DTO 和本表。`TestConfigurationMatrixRoundTrip` 与 `TestConfigurationMatrixDefaultEquivalence` 比较模板、默认值、变更路径、重启要求、脱敏导出、原子保存和回读。`LegacyClients`、`FilterBinding`、`Edition`、`Permissions` 分别回归旧客户端、遮罩绑定、跨版能力和权限。命令在仓库根目录执行。

```sh
go test -p 1 -race -count=1 -run '^TestConfigurationMatrix' ./internal/editor
go test -p 1 -race -count=1 -tags liteweb -run '^TestConfigurationMatrix' ./internal/editor
go test -p 1 -race -count=1 -tags lite -run '^TestConfigurationMatrix' ./internal/editor
```

浏览器需要 Node 可加载 `playwright` 和可运行的 Chromium。可通过 `STREAMBRIDGE_TEST_BROWSER` 指定可执行文件，`STREAMBRIDGE_TEST_ARTIFACTS` 指定受控截图目录。测试在临时目录创建独立工作台并生成两种随机登录码。下列命令覆盖 1366、390 和 320 px 的编辑、校验、保存、重新登录回读、只读模式和隐藏项检查。

```sh
STREAMBRIDGE_CONFIG_MATRIX_BROWSER=1 go test -p 1 -race -count=1 -timeout 165s -run '^TestConfigurationMatrixBrowser$' ./internal/editor
STREAMBRIDGE_CONFIG_MATRIX_BROWSER=1 go test -p 1 -race -count=1 -timeout 165s -tags liteweb -run '^TestConfigurationMatrixBrowser$' ./internal/editor
```

2027-01-02 UTC，Linux amd64、Go 1.27.5，本地合成配置通过三版定向 race 和两版 Chromium 工作台回归。临时构建的三个 CLI 均接受原画主动发布、历史索引和资源预算组合，Standard 单独接受停用的 SRT 或 WHIP 条目，Lite 系列按版本拒绝。Lite `edit` 返回缺少工作台的明确提示。浏览器实测包含附加 MQTT 清除、Webhook 数量限制、GB 计划及虚拟通道编辑、SRT 删除确认与取消、Lite-Web 跨版离线导入和版本提示。现场部署、实际媒体、外部服务与深层业务字段逐选项验收另见[持续清单](roadmap-and-acceptance.md)。
