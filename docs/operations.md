# StreamBridge 部署与运维

## 比对资源与直播负载

在资源页选择采样范围，拖动时间游标查看对应时刻的出流源数、源合计码率、GB 会话数和处理进程数。源码率统计处于 streaming 状态的逻辑源，包含拼接等派生源。GB 会话取自各源点播统计。观察点播回收时，在开始前标记基线，结束后等待进程退出，再查看内存、句柄和协程变化。导出采样中的 streaming、inputKbps、gbSessions 对应前三项。

## v0.9.23-dev · 播放诊断与预览恢复

展开运行状态的视频源「播放诊断」，可查看输入 SPS 对应的 codec_parameter、Profile、Level IDC，以及当前浏览器对 WebCodecs、MP4 MSE 和原生 FLV 的支持声明。HEVC 分别检查 hev1 和 hvc1。此处不创建解码器，平台转码、解封装、连续出画和音画同步需另验。工作台复用既有轮询绘制帧率和码率，前 64 路每路最多 60 个样本、保留五分钟，间断超过 12 秒断开曲线。锁定清除，浏览器解码能力缓存上限 16 项。

单路实时自动预览在收到有效分片头后检测 JPEG 传输停顿。传输或前帧写出达到 3.5 秒时直接转入节省流量模式。等待首个分片头沿用首帧期限。已完成的慢帧先显示再切换。桌面和手机 Chrome 模拟测试覆盖趋势图像素、重连清理、诊断展开与刷新。桌面另测分片停滞、无头等待和慢帧留图。上一轮场景联调曾测得 3737 ms 停顿，复测通过仍需跟踪。

## 选择安装包

按目标系统和 CPU 架构选择发行包。Linux 和 macOS 可用 `uname -m` 查看架构。网关为关闭 CGO 的 Go 单一可执行文件，运行时无需安装 Go 或数据库。原画转发无需 FFmpeg，滤镜与截图需要本机提供 FFmpeg。每个架构提供标准版、Lite-Web 和 Lite 三种包。Lite-Web 保留本地工作台、状态和 WebCodecs 预览，移除 ONVIF、MQTT 与 FFmpeg 滤镜。截图需要本机另行提供 FFmpeg。Lite 再移除工作台。三种版本共用 RTSP、GB28181、热更新及诊断字段。

| 系统 | 架构 | 包名 |
|---|---|---|
| Linux | `x86_64` | `streambridge-linux-amd64.tar.gz` |
| Linux | `aarch64` | `streambridge-linux-arm64.tar.gz` |
| Linux | `armv7l` | `streambridge-linux-armv7.tar.gz` |
| Windows | x64 | `streambridge-windows-amd64.zip` |
| macOS | Intel | `streambridge-darwin-amd64.tar.gz` |
| macOS | Apple 芯片 | `streambridge-darwin-arm64.tar.gz` |

每个表格列出的架构另有 `-lite-web` 和 `-lite` 包，例如 `streambridge-windows-amd64-lite-web.zip` 和 `streambridge-linux-armv7-lite.tar.gz`。Lite-Web 需要本机提供 FFmpeg 才可截图，仍保留原画转发、Web 和 WebCodecs 预览。

解压前，计算下载文件的 SHA-256 并与同一版本 `SHA256SUMS` 中对应文件的值比对。Linux 可用 `sha256sum`，macOS 可用 `shasum -a 256`，Windows PowerShell 可用 `Get-FileHash -Algorithm SHA256`。从源码打包时在项目根目录执行 `./scripts/package.sh`，主机构建环境需安装 Go、Python 3、Bash、tar、zip 和 `sha256sum` 或 `shasum`。脚本会检查包内 CycloneDX SBOM、文件结构、秘密特征和 SHA-256。默认输出到 `dist/packages/`，追加单个目标名（如 `linux-armv7`）可只打该架构的包，校验清单仅覆盖本次生成的归档。

以下命令从解压目录运行。若从源码构建到 `bin/`，将 `./streambridge` 换成 `./bin/streambridge`。Windows 使用 `.\streambridge.exe`。

## 配置与首次启动

1. 把 `configs/gateway.example.yaml` 复制为 `configs/gateway.local.yaml`。Linux 和 macOS 执行 `chmod 600 configs/gateway.local.yaml`，Windows 用文件权限限制访问。示例有两路输入，每路配置两个平台目标。删除多余的输入和目标，替换示例地址、域和标识。
2. 每路输入用唯一的 `sources[].id`。同一路流要发往多个平台时，在该输入的 `targets` 中添加目标。同源同画面版本的 GB 目标共享一次拉流和一次 PS 封装。每个目标独立注册，每个点播会话独立发送媒体。只提供 RTSP 时可省略 `sip` 和全部 `targets`。[RTSP 输出示例](#rtsp-输出滤镜和动态叠加)
3. 同一注册服务器（主机和端口）上，不同目标的 `registration_id`、`device_id` 和 `channel_id` 不能交叉重复。同一个目标内三者可以相同。`registration_id` 默认为 `device_id`，用于 SIP 注册地址和 Contact。`username` 用于 Digest 认证，平台允许时可共用账号。
4. 设置网关进程的环境变量。网关对摄像机主备地址、各输出地址与凭据、录像目录、GB 和 ONVIF 账号密码、启用的 MQTT 地址与凭据、启用的 Webhook 地址与签名密钥执行一次 `${NAME}` 展开，保留变量值中的字面量 `$`。缺少所引用的变量会导致加载失败。已暂停的 MQTT 和 Webhook 保留引用，在重新启用时解析。SIP ID、网卡和滤镜配置直接填值。服务进程和交互终端需要分别确认环境变量可用。

| 示例变量 | 用途 |
|---|---|
| `CAMERA_RTSP_URL`、`CAMERA2_RTSP_URL` | 两个源的完整 RTSP 或 RTSPS 地址，填入各自的 `url` 引用 |
| `GB28181_USERNAME`、`GB28181_PASSWORD` | 平台 A 的 Digest 账号和密码 |
| `GB28181_B_USERNAME`、`GB28181_B_PASSWORD` | 平台 B 的 Digest 账号和密码。若按设备分配凭据，为各目标改用独立的变量名 |
| `CAMERA_ONVIF_USERNAME`、`CAMERA_ONVIF_PASSWORD` | 启用云台时使用独立且具有 PTZ 权限的 ONVIF 账号 |

先在实际运行环境中检查版本和配置。`validate` 解析环境变量并校验本地配置，连通性和平台授权在 `run` 时确认。前台运行时按 Ctrl+C 正常退出。

```sh
./streambridge version
./streambridge validate --config configs/gateway.local.yaml
./streambridge run --config configs/gateway.local.yaml
```

### 旧配置迁移

无版号的旧 YAML 按 v1 读取。要显式写入 `schema_version: 1`，先在受限目录中生成新文件，再用服务实际环境校验。高于当前支持版本的配置会被拒绝。

```sh
./streambridge migrate --config configs/gateway.local.yaml --out configs/gateway.v1.yaml
./streambridge validate --config configs/gateway.v1.yaml
```

`migrate` 校验模板并保留注释和环境变量引用，旧文件中的明文值也会随之复制。输出目录须已存在且支持硬链接，`--out` 要选新文件名。校验后按部署方式切换配置路径或替换原文件，保留升级前的备份。

## 本地工作台

[配置字段与版本](configuration-matrix.md)列出 YAML 字段、对应页面、默认值和保存时保留或清除已有设置的方法。Lite-Web 离线编辑跨版本模板时会提示「运行需 Standard」。

### 虚拟测试源

Standard、Lite 和 Lite-Web 提供独立的 `test-source` 命令，用于本机浏览器、预览和链路诊断。它生成受 Bearer 认证保护的 MJPEG 流。客户端数上限为 4，帧率限制为 1–30 fps，尺寸限制为 64–1920×1080。

    ./streambridge test-source --listen 127.0.0.1:8090 --mode motion --width 640 --height 360 --fps 10

命令会输出流地址和一次性运行令牌。将令牌放入 `Authorization: Bearer <token>` 请求头后访问 `/stream.mjpg` 和 `/telemetry.json`。`/health` 返回帧数、尺寸、帧率、模式和文件帧数量。帧头中的 `X-Frame-Number` 与 `X-Timecode` 可用于对照帧计数。支持运动、彩条、网格、校准图、渐变和帧号时间码图案。令牌只在当前进程内有效，停止进程即失效。

需要让画面按固定素材循环时，可提供受控目录。程序按文件名排序读取最多 64 个 PNG/JPEG，每个文件最多 8 MiB，合计最多 32 MiB。启动时统一缩放到 `--width` 和 `--height` 并编码为 JPEG，运行期间只复用内存中的只读帧。

```sh
./streambridge test-source --listen 127.0.0.1:8090 --frames-dir ./test-frames --width 1280 --height 720 --fps 8
```

目录中的其他扩展名、子目录和非普通文件会忽略。较长的视频素材可通过 `--video sample.mp4` 从已配置的 `STREAMBRIDGE_ASSETS` 目录选择，命令在服务启动前用单线程 FFmpeg 预转换最多 64 张循环画面。它提供 MJPEG 循环输入。RTSP 测试输入 `/test/live` 与网络适配边界见[测试信号源](test-source.md)。

只需编辑配置时，启动独立编辑器。此模式可在设置服务环境变量前校验模板结构，不连接摄像机和平台，也不提供实时状态。

```sh
./streambridge edit --config configs/gateway.local.yaml
```

如需观察点播、注册和丢包情况，退出独立编辑器，在启动网关时加上 `--web`。

在「运行状态」从告警点「定位」查看对应的 GB 目标。遇到多个同名通道，用 Ctrl+K 搜索目标、设备或通道 ID。在「流拓扑」和「点播记录」按同一个本机点播编号核对邀请。换绑时阶段显示当前分支，累计帧数包含该通邀请之前已写出的画面。点播停在等待 ACK、等待关键帧或连接媒体端时，可按阶段查看处置步骤。[点播时间线](playback-timeline.md)

「运行状态」按目标汇总注册、心跳和目录确认。注册确认包含首次注册和续期，目录确认按完整回复数和收到的查询数显示。心跳次数旁可查看最近确认时间。启动播放前后各读取一次状态，先核对目标的 INVITE 是否增加，再看接受、ACK 和实际写帧。若注册和心跳持续确认，INVITE 仍为零，可核对播放入口对应的设备、平台是否复用旧流以及邀请送达的网关。[信令字段说明](playback-timeline.md#注册与目录确认)

```sh
./streambridge run --config configs/gateway.local.yaml --web
```

- 在网关所在主机打开终端显示的地址，默认为 `127.0.0.1:8080`。工作台默认监听本机回环地址。端口冲突时用 `--web-port` 指定其他端口，或用 `--web-port 0` 自动分配并避开 `rtsp_listen` 的端口。`run --web` 在网关监听启动后显示地址。输入终端显示的临时编辑码，刷新页面或锁定后需重新输入。
- 在「网络与日志」中填写 SIP 和 RTP 参数，在「摄像机」下编辑「输入与重连」「GB28181 目标」和「ONVIF」。已保存的敏感项留空保留原值，输入新值可替换。「导出脱敏模板」会将直接填写的拉流地址、账号和密码替换为环境变量引用。导出文件仍包含平台地址和标识。
- 打开「配置工具」。「校验」检查模板结构，「试运行检查」在工作台进程中展开变量、校验配置、检查版本能力和所需的 FFmpeg 编码器及素材。检查过程无需写盘或连接设备。硬件驱动和实际出帧需在运行后核实。「预览变更」列出变动路径和类型，并提示是否需要重启。
- 迁移已有配置时，选择「配置工具 → 导入脱敏模板」，上传不超过 2 MiB 的单份 gateway YAML。预检只显示变更字段名和生效方式。确认「替换并保存」后，上传的配置会替换整个文件，包括旧有凭据设置。先为网关服务设置所引用的环境变量，再按提示应用或重启。出现磁盘修订冲突时，重新加载并重新确认。API 使用同源认证的 `POST /api/config/import`，上传原始 `application/yaml`，携带 `X-Config-Revision`。预览通过后以同样的文件和修订提交 `?mode=save`。
- 在视频源的「GB28181 目标」中可启用或停用一个平台，也可批量修改当前视频源的目标。独立注册的虚拟通道有对应开关，多个目标时提供批量操作。YAML 在相应目标中设置 `disabled: true` 停用，省略时启用。平台停用会保留原有的定时时段、凭据和媒体绑定。保存并应用后，在运行状态查看「已停用」和「时段外」。
- 「默认允许点播」可单独设置。对应目标的 YAML 为 `playback_paused: true`，省略时允许点播。修改默认值并应用会清除该目标的临时设置。参见[运行时点播管理](#运行时点播管理)。
- 点「保存配置」后，在运行模式点「应用配置」加载磁盘版本。独立编辑器仅负责文件，运行中的服务可通过 `--watch` 或重启加载。检测到其他进程修改文件时会返回 409，请重新载入后再编辑。
- 「配置历史」在配置文件旁以 AES-GCM 加密保存经工作台改写前的原始 YAML，最多 8 份、合计 4 MiB。密钥和密文文件只应由运行网关的账号及管理员访问，Windows 上应让配置目录继承同等 ACL。每版最多列出 32 条差异路径，字段值隐藏。点「恢复此版本」会放弃未保存的编辑、检查文件修订并将旧版写回磁盘，运行模式还会校验当前环境。已启用 `--watch` 的网关会尝试自动加载。历史在进程重启后仍可恢复，跨主机迁移仍需另存并保护备份。

同源认证 API `POST /api/rollback` 可保存并尝试立即应用指定历史版本。响应将 `saved`、`applied` 和 `restart_required` 分开。如果热应用失败，路由会尝试原子恢复回滚前的磁盘 YAML。它只恢复已保留的模板历史，不会自动回滚二进制或外部素材。
- 默认只监听 IPv4 回环地址。默认每次启动都生成随机编辑码。重定向标准输出时，增加 `--web-code-file /受限目录/session.web-code`，首次使用指定一个尚不存在的文件。Unix 下以 `0600` 创建，Windows 需限制父目录 ACL。进程运行时持有文件锁，正常退出时清理。远程访问时可用 SSH 转发，浏览器的 IP 和端口须与工作台显示的地址一致。[Windows 服务与转发](#windows-服务)
- 认证失败会按客户端来源地址限速：任意 60 秒内连续 8 次失败后冷却 30 秒，响应包含 `Retry-After`。成功登录清除该来源的失败计数。失败来源跟踪有固定容量，超出容量时使用一个短期汇总桶，避免异常来源数量造成无界内存增长。重启会清空限速状态。
- 经防火墙限制后需从局域网浏览器访问时，增加 `--web-listen 0.0.0.0` 监听全部 IPv4 网卡。工作台只接受本机已配置 IPv4 地址作为 Host，接口地址会在启动时列出。LAN 访问必须使用对应的数字 IP 和监听端口，并将 TCP 入站规则限定到所需私有子网。不要将工作台端口直接暴露到公网。
- 需要直接提供安全上下文时，可同时传入 `--web-cert-file /受限目录/web.crt --web-key-file /受限目录/web.key`。两个参数必须成对出现，启动输出会使用 `https://` 地址，证书轮换后重启网关生效。私钥应限制为服务账号和管理员可读，证书链应由现场终端信任的 CA 签发。未配置证书时仍使用 HTTP 和登录码认证，HTTPS 不会绕过登录码或 Host/Origin 校验。
- 固定登录码用 `--web-login-file /受限目录/fixed.web-code`，与 `--web-code-file` 二选一。事先在独立文件中写一行 8–128 位可打印 ASCII 字符，排除空格，允许末尾 LF 或 CRLF，保存为无 BOM 文本。Unix 只允许属主读写，Windows 限制目录和文件 ACL 仅服务账号及管理员可读。`edit` 或 `run --web` 启动时读一次，文件保留到下次启动。轮换时更换文件内容并重启。请将该文件和 YAML、诊断、事件日志分开存放。登录码授予配置和运行管理权限。
- 按画面授权可用 Standard 或 Lite-Web 的 `--web-accounts-file`。启动时加载独立 JSON 数组。用 `id` 标识账号，`role` 选 `observer`（状态）或 `viewer`（状态、直播、截图和独立授权的历史媒体），`code` 使用独立生成的 8–128 个可打印 ASCII 字符，排除空格。每个登录码和账号 ID 必须唯一。单个文件最多 64 KiB、64 个账号，每账号最多 128 项画面授权。修改后重启。Unix 文件权限用 0600，Windows 仅授权管理员和运行服务的账号，放在素材和配置历史目录之外。局域网传输建议启用 HTTPS。
- 例如只允许查看处理后画面时，将 `streams` 设为 `["north/mask","north#door"]`。前者选滤镜，后者选虚拟通道。原画需单列 `north`。ID 各段限 1–128 位英文字母、数字、点、短横线或下划线，禁止单独的点或双点。按名称精确授权，调整或复用名称时请同步检查画面内容。遮罩必须在所授权的分支中配置。仅 Standard 有滤镜和虚拟通道。监看账号登录后仅看到授权列表。独立编辑模式没有实时画面。

- 可额外配置只读监控账号 `--web-readonly-login-file /受限目录/viewer.web-code`。它与编辑码使用独立文件和不同登录码。只读账号可访问状态、健康、指标、诊断、缩略帧预览、素材只读内容及有界历史读取等 GET 接口。它不能保存、应用或恢复配置，触发录像或工作流，编辑变量/滤镜/场景，导入素材或执行其他 POST/PUT/DELETE。服务端按方法和路由白名单强制拒绝越权请求，页面隐藏配置与操作入口。该账号也应遵守上一条的文件权限要求，并与配置、日志和编辑登录文件分开。
- 文件不存在时可新建，父目录需已存在。编辑器要求单份 YAML、已知字段、普通文件且大小不超过 2 MiB。保存会按结构重新生成 YAML，原始注释、锚点和排版会丢失。完整环境变量引用会保留，混合了固定内容和变量的拉流地址以隐藏值处理，导出时整项改为新变量。直接填入的秘密会写进本机配置文件。仅有读取权限时可以导出脱敏模板。

### 历史与录像只读授权

在账号文件中按所需用途列出精确画面 ID。`viewer` 可同时使用下表三项授权，也可只配历史或磁盘录像。

| 字段 | 示例 | 权限 |
|---|---|---|
| `streams` | `["north/mask","north#door"]` | 确切画面的状态、直播和截图。`observer` 使用此字段查看状态。 |
| `history_read` | `["north"]` | 原画来源的历史索引、回放和 PS 导出。来源须启用 `history`。 |
| `recording_read` | `["north#door"]` | Standard 的指定来源或虚拟通道已完成录像列表和下载。该画面的录像配置须处于启用状态。 |

历史环形缓存只存原画。授权滤镜或虚拟通道直播不会授予原画历史。原画与虚拟通道录像分别授权。全局 `--web-readonly-login-file` 继续允许读取来源历史。磁盘录像需要编辑账号或包含该流 `recording_read` 的监看账号。服务账号 `recordings` 授权用于触发事件录像。

登录工作台后，在「运行状态」选择「历史回放」或「本地录像」。历史支持 10 秒窗口和时间偏移。录像列表按开始时间倒序，包含已完成的循环和事件文件。直接浏览器下载支持最大 64 MiB 的文件。更大的文件可在支持文件流式写入的安全上下文中保存，或通过同一授权 API 下载。

| API | 参数与限制 |
|---|---|
| `GET /api/source-history` | `source`、`seconds` 和 `offset_seconds`。一次一个索引请求。 |
| `GET /api/source-history/replay` | 同一时间窗。省略 `format` 输出 PS。`preview` 输出 WebCodecs 帧记录，`mjpeg` 输出 FFmpeg 兼容预览。每次回放最多 64 MiB、同一时间只处理一个。监看账号的视频预览单次最长 60 秒。 |
| `GET /api/recording/files` | `source`，可选 `limit`（1–100，默认 25）及 `before`。下一页使用响应的 `next_before`。虚拟通道的 `#` 按 URL 规则编码为 `%23`。每次最多扫描 3 秒。 |
| `GET /api/recording/content` | `source` 与列表返回的完整 `file` 文件名。支持 HEAD 和单字节范围，一次一个下载，最长 2 分钟。到期被回收的文件返回 404。 |

认证使用 `Authorization: Bearer <登录码>`。录像列表不返回绝对路径或正在写入的文件。读取文件须为同一录像目录下的正常完成文件，拒绝链接和目录替换。账号文件与网关 YAML 独立管理。

### 自动化服务账号

Standard 的 --web-accounts-file 还接受 role 为 integration 的服务账号。与监看账号共用文件，使用独立 id、code 和下列授权数组，总计最多 128 项。只允许调用授权 API，不能登录工作台。请求使用 Authorization Bearer，变量和录像写入须带服务地址对应的 Origin 及 application/json，工作流输入允许无 Origin 的服务端请求。默认拒绝跨站请求。

| 字段 | 精确授权示例 | 可用操作 |
| --- | --- | --- |
| read | business:temperature | GET /api/variables?namespace=business&key=temperature，只读单项 |
| write | business:temperature | POST /api/variables，单独授权时只允许 set，必须指定 1 至 86400 秒 TTL。递增、比较写入、删除以及集合、队列、环形记录和时间窗口操作另需同键 read |
| recordings | cam#door | POST /api/recording/trigger，指定源或虚拟通道，要求已启用事件录像 |
| scenes | cam/main/banner/overlay | 仅配合 workflows，依次指定源、滤镜、场景和模式。模式为 set、insert、overlay 或 fault，按完整路径匹配。 |
| appearances | cam/main/insert/trigger/alarm | 仅配合 workflows，依次指定源、滤镜、规则、动作和可选事件名。取消使用 cam/main/insert/cancel 单独授权 |
| webhooks | operations | 仅配合 workflows，允许所授权工作流向此稳定接收方 ID 排队通知 |
| snapshots | cam/privacy | 仅配合 workflows，允许工作流截取指定画面。可授权原画、滤镜或虚拟通道。服务账号无法下载工作流截图 |
| mqtt_publish | edge/operations | 仅配合 workflows，按 MQTT 发布客户端 ID 和主题别名授权出站通知 |
| gb_playback | cam/primary/device-one/pause | 仅配合 workflows，按来源、目标 ID、设备 ID 和动作逐项授权。允许点播（resume）或恢复默认（reset）须分别授权 |
| workflows | sensor | POST /api/workflow/input 的 node_id 填 graph.sensor。只允许已保存图，工作流的所有分支及其固定目标均须通过授权。可用条件和受限脚本，禁止动态动作目的地 |

服务账号的工作流响应仅含 accepted 与 pending。事件沿用共享去重、并发和防抖限制。服务账号不能列出变量、查看历史、执行独立节点或编辑工作流。调整授权需重启。账号文件放在受限目录，独立于可编辑配置。

MQTT 客户端可填 `workflow_account` 绑定 integration 账号。绑定后仅订阅 `workflow_ids` 和 `variable_inputs` 声明的主题，直接叠字、录像、场景主题关闭。调用工作流需有图及全部固定动作目标授权。直写变量必须绑定账号并获完整 `namespace:key` 写权限。两个入口共用客户端速率上限。[MQTT 工作流与服务账号](workflows.md#mqtt-工作流与服务账号)

### Windows 进程趋势

资源页中的线程来自进程快照，TCP / UDP 端点为当前 PID 的 IPv4 和 IPv6 TCP 监听与连接、UDP 绑定表行数之和。多地址监听、连接状态转换和浏览器自身的管理连接都会影响数值。Windows 的端点行数与 Linux 的套接字描述符口径不同。采样失败时省略该项，成功测得零时保留零。只保留计数，按需每五秒最多刷新一次，每个系统表临时缓冲上限 1 MiB。结合句柄、协程和工作集观察重复点播结束后的回落。

### 定位图层与设置品牌

「设置 → 品牌与外观」可以分别上传或选择工作台 Logo 和登录页 Logo。登录页图片会公开显示，最长边为 1024 像素。工作台图片只在登录后显示。支持 PNG、JPEG，最大 8 MiB。素材目录设置见下方「受控素材目录」。可在本页预览产品名称、品牌色、主题和信息密度，保存并应用后重新打开页面核对。

「滤镜模板 → 浏览预设」可按用途筛选，再搜索名称或说明。选中预设后可查看处理负载和素材要求。切换输入规格可比较单个处理分支的解码和编码像素率。随网关启动时点「读取当前源」，取所选源最近一次运行采样的分辨率和帧率。重新读取只替换一条采样，离线或暂无有效帧率时沿用所选规格。此值按输入和输出宽、高、帧率相乘，未计滤镜复杂度、硬件加速及码率，实际 CPU、RSS 请查看资源监控。创建可编辑副本后，先检查草稿，再分配输出并应用。仅浏览或搜索不会更改输出。

「滤镜模板 → 图层属性」右侧选择器可按序号跳到目标图层，包含分组、锁定和停用状态。图层条获得焦点后用左右键切换，Home 和 End 跳到首尾。正式编码排队或 CPU 达限时，草稿预览会结束。等待资源页的排队数归零、CPU 限制解除后再打开草稿。

### 预览摄像机

在「运行状态」选择摄像机并点「预览」。本机回环地址和 HTTPS 优先使用浏览器 WebCodecs 解码原始视频，H.265 支持取决于浏览器、系统和硬件。局域网数字 IP 的 HTTP 页面通常不属于安全上下文，工作台会自动改用 MJPEG 兼容预览。该路径由主机 FFmpeg 解码 H.264 或 H.265，最多 8 fps、宽度最多 960 像素，画质和细节低于原始预览。缺少 FFmpeg 时会明确显示不可用，安装 FFmpeg 后重试。页面显示累计帧数、缩略画面变化次数和最长绘制间隔。低帧率输入按媒体时间选帧，避免复制静帧。首帧等待 5 秒或绘制中断 3 秒后显示等待提示。先检查源帧是否增长，再核对编码分支的输入、输出与队列溢出。切换页面、隐藏标签页或点「停止预览」会取消 HTTP 请求并释放媒体订阅和解码进程。

建议在不可信或跨网段环境用 HTTPS。工作台可以直接加载证书，也可在本机 Nginx 终止 TLS，再代理到只监听回环地址的工作台。为浏览器可访问的 DNS 名称安装受信任的证书。以下配置在 `http` 块中校验外部 `Origin`，只有预期的 HTTPS 来源才会转换为合法的回环地址。无 `Origin` 的请求仍按后端规则处理。关闭代理缓冲可以缩短 WebCodecs 和 MJPEG 到浏览器的延迟。

~~~nginx
map $http_origin $streambridge_upstream_origin {
    default                         rejected;
    ""                              "";
    https://streambridge.example.local http://127.0.0.1:8080;
}

server {
    listen 443 ssl;
    server_name streambridge.example.local;
    ssl_certificate /etc/ssl/certs/streambridge.crt;
    ssl_certificate_key /etc/ssl/private/streambridge.key;
    location / {
        if ($host != streambridge.example.local) { return 421; }
        if ($streambridge_upstream_origin = rejected) { return 403; }
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host 127.0.0.1:8080;
        proxy_set_header Origin $streambridge_upstream_origin;
        proxy_buffering off;
        proxy_request_buffering off;
        proxy_read_timeout 1h;
    }
}
~~~

将 streambridge.example.local 解析到工作台主机，并用 https://streambridge.example.local/ 登录。内部自签证书必须由客户端设备信任的本地 CA 签发，直接使用浏览器忽略证书的自签名方式可能无法建立安全上下文。HTTP 和 HTTPS 都必须保留登录码认证，不要把端口开放到公网。工作台后端仍绑定 127.0.0.1，Nginx 管理 TLS 证书和对外防火墙规则。

实时 MJPEG 支持同时打开两个画面或画质组合，总计最多八个连接。相同画面和画质共享一个解码进程。慢连接只取最新帧，单独降低帧率。资源监控的「兼容预览」分列实时连接和解码进程，历史、草稿与对比预览需先关闭实时 MJPEG。

每个预览占一个 `max_sessions` 名额，按需模式下会触发拉流。页面上的媒体会话数统计已收到 ACK 的 GB 会话。预览仅显示视频，若预览流畅但平台画面停住，继续核对目标写出计数、接收端解码和播放链路。

「静止画面检测」由浏览器每秒比对一次 32×18 的缩略画面。连续约 5 秒变化很小时会提示静止，固定机位也可能触发。结合显示帧数、场景中的时钟或移动物体判断画面是否真正冻结。

## 配置热更新

```sh
./streambridge run --config configs/gateway.local.yaml --watch
```

`--watch` 每两秒读取配置，内容变化后自动尝试加载。外部编辑时先生成完整文件，再同目录替换。工作台的「应用配置」会检查保存时的文件修订。两种方式都会检查单份 YAML、已知字段、环境变量、身份冲突和版本支持。校验失败时继续使用当前运行配置，磁盘文件仍需修复。服务进程从启动时的环境读取变量，更新系统环境或环境文件后需重启。

| 变更 | 生效范围 |
|---|---|
| 添加、修改或删除一个 GB 目标 | 保持 GB 模式时仅影响该目标的对话和注册，修改后需由平台重新点播该目标。 |
| 修改源 ID、地址、队列、重连、关键帧请求或 ONVIF | 重建该源及其下所有目标，该源的预览也会结束。正在录像的同 ID 输入需重启。 |
| 修改滤镜模板 | 更新使用该模板的分支，清空排队数据并等待新画面。其余模板及原画分支继续运行。 |
| 修改 `log_level` | 修改当前进程日志级别。 |
| 修改全局 `sip`、`rtsp_listen`、MQTT、Webhook、资源预算，启用首个或移除最后一个 GB 目标，修改已有来源的录像设置 | 整份新配置待重启生效。 |

成功应用表示路由已切换。平台的实际授权、摄像机连通性和媒体建立结果请在运行状态中确认。

## 网络与端口

| 通路 | 配置与方向 |
|---|---|
| RTSP 输入 | 放行网关到摄像机的 RTSP 控制连接。`rtsp_transport` 可选 `auto`、`tcp` 或 `udp`。UDP 还需允许摄像机向协商的端口回传媒体，受限网络可选 TCP 交错传输。 |
| SIP/UDP | `sip.listen_address` 默认 `0.0.0.0:5060`。允许平台与该端口双向通信。网关使用同一绑定套接字发送 REGISTER 和 Keepalive。`sip.advertised_ip` 填平台可达的单播 IPv4 地址，通配监听时必须显式填写。 |
| RTP/UDP 输出 | `sip.rtp_listen_ip` 选择本地媒体网卡。每个 UDP 会话从 `sip.rtp_port_min` 至 `sip.rtp_port_max` 分配一个可用本地端口（默认 30000 到 30100，含两端），向 SDP 指定的接收端发送。 |
| 主动 RTP/TCP 输出 | 平台监听 SDP 给出的端口，提供 `a=setup:passive` 或 `actpass`。网关应答 `active`、`a=connection:new` 和端口 9，收到匹配的 ACK 后，从 `sip.rtp_listen_ip` 和系统分配的临时端口主动连接平台。防火墙应允许这一出站连接。 |
| ONVIF 控制 | 启用后，允许网关连接摄像机设备服务使用的 HTTP(S) 端口。 |

多网卡部署时，在每个源的 `rtsp_listen_ip` 填摄像机侧本地单播 IP，同时绑定 RTSP 控制连接和 UDP 收包端口。该地址族需匹配主备输入。平台侧使用 `sip.listen_address` 绑定信令出口、`sip.rtp_listen_ip` 绑定媒体出口。对外通告地址由 `sip.advertised_ip` 指定。通过 `doctor` 检查本机接口，再核对各目的网段的路由。

若多次点播都有 ACK，随即 `tcp_dial` 且写出 0 帧，先查 `sip.rtp_listen_ip`。Windows 用 `Find-NetRoute -RemoteIPAddress <媒体IP>`，再加 `-LocalIPAddress <绑定IP>` 比较可达性。Linux 可用 `ip route get <媒体IP> from <绑定IP>`。媒体与 SIP 地址可不同。若由系统路由决定出口，可把 `rtp_listen_ip` 设为 `0.0.0.0`，重启后确认时间线有 `connected_ms` 和持续增长的 `video_frames`。新版将地址不可用、目的不可达、拒绝连接和拨号超时进一步标为 `tcp_dial_bind`、`tcp_dial_route`、`tcp_dial_refused` 和 `tcp_dial_timeout`。

在同一来源增加 `backup_url: ${BACKUP_RTSP_URL}` 后，主路断开先尝试备用地址，连续失败时按重连策略交替尝试。若看到输入字节增长，状态却一直为 `waiting_keyframe`，先核对摄像机关键帧间隔。主备地址不同且持续收到视频包时，普通接入从 PLAY 成功开始最多等待 `max(R, min(5 × R, 30 秒))` 才换路，R 为读取超时。默认固定 TCP 等待上限为 30 秒。自动传输从 UDP 开始时另留 3 秒切换时间。

备用连接出画后，默认每 30 秒向主路发一次 RTSP DESCRIBE。用 `primary_probe_seconds` 可调整为 5–3600 秒，省略或填 0 使用默认值。主路公布可用 H.264/H.265 轨道后，网关关闭备用连接再试播主路，两个地址始终只拉一路。试播可能短暂中断画面，失败后切回备用并延长下次探测间隔。结合 `using_backup`、探测次数和视频帧增长判断实际恢复，详见[主备选择和超时](source-recovery.md)。每个来源共用一套 ONVIF 端点，启用云台前需核实控制对象。

平台的 SIP 请求须来自目标 `server` 对应的 IP，From 用户应匹配 `server_id`。媒体接收端默认使用该服务器的 IPv4 地址。信令与媒体分机部署时，在目标 `media_ips` 中逐个列出额外的单播 IPv4 地址。此列表仅授权 RTP 目的地址，SIP 来源仍按 `server` 校验。

网关从该平台的成功注册响应和本次注册期间最近一次有效的心跳响应中，读取 Via 的 `received` 和 `rport`。只有 INVITE 的 Request-URI 同时匹配映射的 IP 和端口时，才把这组 NAT 映射写入会话 Contact，供平台回送 ACK 和 BYE。匹配的 BYE 或 TCP 接收端断开会释放对应输出。正常停机时，每个有效注册都会限时尝试发送 `Expires: 0` 的 REGISTER。注销失败会记录日志，平台保留的绑定按已授予的期限到期。

## 低配设备调优

「网络与日志」中可选「资源模式」并点「填入建议值」。极简、节能、均衡分别设置 Go 软内存预算 64、128、256 MiB，Go 并行度 1、2、4，标准版转码名额 1、1、2。高性能将这些字段置零，沿用启动环境的 Go 策略并解除转码名额限制。可自定义调整，保存后重启。FFmpeg 子进程的内存需另计。

- `memory_limit_mib` 可填 0 或 32–1,048,576 MiB，影响 Go 垃圾回收频率，进程 RSS 可能超过该值。`max_procs` 可填 0–256。工作台显示 Go 堆、运行时申请的总内存、GC 次数/累计暂停和 goroutine 数。Linux 还显示 RSS、私有页、文件描述符、socket 和线程数，Windows 显示工作集、PrivateBytes 和句柄数。不同字段的测量范围不同，不能相加；缺失字段表示当前平台没有低成本接口。
- 标准版 `filter_max_workers` 范围 0–256，滤镜与拼接共享限额，排队时暂缓订阅上游。Linux、Windows 的 `filter_cpu_limit_percent` 默认 0，填 1–100 可按整机 CPU 暂缓新转码，已有处理继续。观察 `filter_limit.active` 和 `waiting` 评估等待时间。[CPU 阈值与恢复](cpu.md)

先根据摄像机码率和同时点播数估算带宽。每路源只拉一次，**每个会话都要发送一份完整的编码流**。例如，约 6 Mbit/s 的源同时点播两次，合计上行约 12 Mbit/s，另需预留封装、传输开销和关键帧突发带宽。若持续超出链路容量，可降低摄像机码率，改用子码流地址，或限制并发数。

下表字段按 `sources[]` 中的每一路源配置，`reconnect` 下的两个字段用于控制重连。旧配置省略这些字段时应用默认值。

| 字段 | 默认值 | 调整方法 |
|---|---|---|
| `on_demand` | `false` | 默认启动即拉流。低频点播可改为 `true`，有媒体订阅时再连接摄像机，空闲时仍维持 SIP 注册与心跳。首次点播需等待建连和关键帧。 |
| `keyframe_request` | `off` | `auto` 读取所选视频轨道的 SDP 反馈声明，优先请求 PLI，再选 FIR。确认相机支持时可指定 `pli` 或 `fir`。新加入、输入视频中断、输出恢复读取后需要补关键帧均可触发请求，每条连接每秒最多一次。持续收到视频包且仍有订阅时，每轮最多发送三次，收到可解码关键帧后停止重试。相机决定响应时间，关键帧可能引起码率峰值。 |
| `idle_timeout_seconds` | `10` | 按需模式下，最后一个活动订阅结束后延迟停流的秒数。间隔内再次点播可复用拉流连接。 |
| `read_timeout_seconds` | `10` | 首个有效视频帧之后，即使音频持续到达，视频停帧达到此秒数也会触发重连。底层 RTSP 客户端读取与请求另留 1 秒用于补偿整秒取整。详见[首画和主备切换](source-recovery.md)。 |
| `primary_probe_seconds` | 有备用源时 `30` | 备用源工作期间检查主路可恢复性的间隔。只发送 DESCRIBE，不同时播放第二路媒体。填 0 使用 30 秒默认值。 |
| `reconnect.min_seconds`、`reconnect.max_seconds` | `2`、`30` | 断线后的退避基准从最小值逐次翻倍到最大值，实际等待带有少量随机浮动。 |
| `max_sessions` | `0` | 来源及其各个输出分支分别使用这个上限。`0` 表示不限。每个分支内，PS、访问单元读者与等待 ACK 的点播共用配额。两个原画 GB 目标占两个来源名额，共用一个滤镜时占一个来源名额和两个滤镜输出名额。[在播换绑](scene-director.md#同一摄像机两路-gb-在播换绑) |
| `queue_size` | `64` | 每个会话缓冲的 PS 帧数，包含音频和视频。允许 1 到 1024，填 0 使用默认值。 |
| `queue_max_kib` | `2048` | 每个目标会话排队的 PS/访问单元有效载荷预算，单位 KiB。`0` 使用默认值。每个队列最多额外保留一个最大 8 MiB 的随机访问帧，后续画面仍受常规预算约束。 |
| `queue_max_ms` | `500` | 每个目标会话中帧允许停留的网关应用层时间。`0` 使用默认值。TCP 内核和播放器缓存不计入。 |
| `ps_mux_rate_kbps` | `0` | PS 声明复用速率，单位 kbit/s。默认沿用 gomedia 的 `program_mux_rate=6106` 和 `rate_bound=26234`（每单位 50 B/s）。严格按头部声明处理高码率的接收端，可填写含封装开销的峰值，例如 `64000`。系统头的上限随声明值提高。摄像机决定实际码率。 |

例如，低频点播、最多两个并发会话的设备可从下面的参数开始试调。把这些字段合并到现有源配置中，在目标板上观察首帧耗时、上行带宽、CPU、RSS 和队列溢出增量。

```yaml
on_demand: true
idle_timeout_seconds: 10
max_sessions: 2
queue_size: 32
queue_max_kib: 512
queue_max_ms: 500
```

帧数、字节或帧龄触及限制时，网关会清空该会话的积压，接收当前新帧并标记不连续，从可解码的随机访问帧恢复。其他会话独立发送。即使没有新帧入队，发送端也会跳过已过期的帧。达到或超过字节预算的随机访问帧可以单独保留，每个慢目标队列最多保留一个额外大随机访问帧，其后方仍使用完整常规预算。普通预测帧没有额外预算，后续帧超过常规字节限制时会触发该队列恢复。默认 2 MiB 预算加一个最多 8 MiB 的大关键帧，单个慢目标在该队列中的媒体载荷上限约 10 MiB，另计正在写出的数据、元数据和进程自身开销。

RTSP 输入按 RTP 时间戳累计分片载荷，累计量设为 8 MiB 加 64 KiB packetization allowance。解码后的 AU 再按包含 Annex B 起始码的大小检查 8 MiB 硬上限。超限 AU 不进入 history、PS 或输出 fanout；丢弃该时间戳剩余包，重置视频解码器并等下一可解码随机访问帧。状态 JSON 提供 `oversized_access_units` 累计值，Prometheus 提供 `streambridge_rejected_oversized_access_units_total`。该计数与达到队列预算的 `oversized_frames` 分开。

## 作为系统服务运行

### Linux / systemd

1. 创建非特权用户和同名组 `streambridge`，新建 `/etc/streambridge`。安装程序到 `/usr/local/bin/streambridge`，把已校验的配置放到 `/etc/streambridge/gateway.yaml`，确保服务账号可读。素材根目录使用 `/var/lib/streambridge/assets`，由 `StateDirectory=streambridge` 保障运行账号可写。
2. 把所需变量按每行一个 `NAME=value` 写入 `/etc/streambridge/secrets.env`，由 root 持有并设为 `0600`。系统服务管理器负责读取这个文件。示例单元在启动前执行 `validate`，并以只读方式访问配置目录。
3. 用管理员权限安装并启动服务。

```sh
sudo install -m 0644 deploy/systemd/streambridge.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now streambridge.service
systemctl status streambridge.service
sudo journalctl -u streambridge.service -n 100
```

如需使用工作台改配置，可用对配置文件和目录均有写权限的本地账号执行 `streambridge edit --config /etc/streambridge/gateway.yaml`。保存通过同目录临时文件替换，Unix 下新文件属于编辑账户，权限为 `0600`。若以 root 编辑而服务账号是 `streambridge`，重启前重新授予服务组读取权限。

```sh
sudo chown root:streambridge /etc/streambridge/gateway.yaml
sudo chmod 0640 /etc/streambridge/gateway.yaml
sudo systemctl restart streambridge.service
```

### Windows 服务

将程序、脚本和配置保存在固定目录。在解压目录以管理员身份打开 PowerShell。

```powershell
.\deploy\windows\install.ps1 -GatewayPath .\streambridge.exe -ConfigPath .\configs\gateway.local.yaml
Start-Service StreamBridge
Get-Service StreamBridge
```

脚本默认创建自动启动的 `StreamBridge` 服务。默认素材目录为 `%ProgramData%\StreamBridge\assets`，ACL 仅允许 `SYSTEM` 和本机管理员访问，`STREAMBRIDGE_ASSETS` 通过该服务的环境区注入；可用 `-AssetsDirectory` 指定其他本机盘上的受控目录。工作台 Logo、滤镜图片、视频、字体和动态文本素材都可写入该目录。已有计划任务部署需在启动脚本中设置 `STREAMBRIDGE_ASSETS` 并创建受限目录。首次安装需要自动应用配置和停帧记录时，可在安装命令后加上 `-WatchConfig -DiagnosticsPath .\gateway.diagnostics.json -StallSeconds 5`。程序响应服务控制管理器的启动、停止及关机事件。需要重启时执行 `Restart-Service StreamBridge`。

上面的基础安装和下面的带工作台安装任选一种。脚本只创建新服务，发现同名服务时会退出。标准版或 Lite-Web 可用 `-EnableWeb` 开启工作台，选择固定端口并为登录码指定一个全新或空的专用目录。脚本将该目录 ACL 收紧到 `SYSTEM` 和本机 `Administrators`，服务仍使用自动启动。

```powershell
.\deploy\windows\install.ps1 `
  -GatewayPath .\streambridge.exe `
  -ConfigPath .\configs\gateway.local.yaml `
  -EnableWeb `
  -WebPort 18080 `
  -WebListen 127.0.0.1 `
  -WebCodeFile 'C:\ProgramData\StreamBridge\web-code\session.txt'
Start-Service StreamBridge
Get-Service StreamBridge
Get-Content -LiteralPath 'C:\ProgramData\StreamBridge\web-code\session.txt' -Raw
```

安装脚本默认传入 `--web-listen 127.0.0.1`。需要局域网浏览器访问时，改用 `-WebListen 0.0.0.0`，然后在防火墙开放该 TCP 端口并只允许所需网段。例如同时允许摄像机侧和管理侧私有子网：

```powershell
New-NetFirewallRule -DisplayName 'StreamBridge Web - LAN only' `
  -Direction Inbound -Action Allow -Protocol TCP -LocalPort 18080 `
  -LocalAddress Any -RemoteAddress '192.168.205.0/24','10.126.126.0/24' `
  -Profile Any
```

将示例网段替换成现场网段。工作台启动时输出各已配置 IPv4 地址，在同一可达网络内使用 `http://服务器网卡地址:18080/`。例如服务器有管理侧和摄像机侧地址时，两者都可作为访问地址。若端口冲突，检查现有监听器或 Windows `portproxy` 映射，再启动服务。登录码仍由启动参数指定的受限文件管理，避免写入日志。

不使用局域网监听时，可继续访问 `http://127.0.0.1:18080/`，也可从运维电脑建立 SSH 隧道：先在本机运行 `ssh -N -L 18080:127.0.0.1:18080 管理账号@服务器地址`，再打开同一个本机 URL。

若断电留下本程序生成的 `sbw-` 格式临时码，下次启动会取得锁并自动换码。升级时若遇到旧版无前缀文件，先确认旧进程已退出、该路径为临时码专用文件，再移走旧文件并重启。工作台返回 401 时，请重新读取现用文件。

已使用任务计划程序部署的主机，用 `Get-ScheduledTask -TaskName StreamBridge` 核对任务状态、开机触发器及执行账号。此类部署由启动脚本传入 `run --web --web-port 18080 --web-listen 0.0.0.0 --web-login-file <受限文件>` 等参数，通过任务计划程序管理启停。每个实例只启用一种自启方式，避免两个进程争用 SIP 端口和注册身份。

### macOS / launchd

复制 `deploy/macos/com.example.streambridge.plist` 到受保护的位置，替换环境变量占位符。模板使用 `/usr/local/bin/streambridge` 和 `/usr/local/etc/streambridge/gateway.yaml`，日志写入 `/var/log/streambridge.log` 和 `/var/log/streambridge.err`。选择能读取配置并写入日志的服务账号，限制包含凭据的 plist 的读取权限。

以系统级服务为例，在配置好的 plist 中添加 `UserName` 键并指定非特权服务账号。未指定时，系统级 launchd 服务以 root 运行。将模板安装到 `/Library/LaunchDaemons/` 并以管理员权限编辑占位符。文件所有者应为 `root:wheel`，权限为 `0600`。素材目录只开放给服务账号和管理员。

```sh
sudo install -o root -g wheel -m 0600 deploy/macos/com.example.streambridge.plist /Library/LaunchDaemons/com.example.streambridge.plist
sudo install -d -o root -g wheel -m 0700 /var/db/streambridge/assets
sudoedit /Library/LaunchDaemons/com.example.streambridge.plist
sudo plutil -lint /Library/LaunchDaemons/com.example.streambridge.plist
# 若 plist 设置了非 root 的 UserName，将 streambridge 和 staff 替换为实际账号和组
sudo chown streambridge:staff /var/db/streambridge/assets
sudo launchctl bootstrap system /Library/LaunchDaemons/com.example.streambridge.plist
sudo launchctl print system/com.example.streambridge
```
系统服务以 root 运行时跳过 `chown` 命令。素材目录权限保持 `0700`。

仅更新网关 YAML 后，可用 `sudo launchctl kickstart -k system/com.example.streambridge` 重启。修改 plist 后，先用 `sudo launchctl bootout system/com.example.streambridge` 卸载，再重新执行 `bootstrap`。

## 正式版升级与回滚

候选程序替换前可使用 `update --config configs/gateway.local.yaml` 执行本机配置校验。未通过时保留当前程序和回滚副本。已启用诊断文件的 Linux systemd 或 Windows SCM 服务可用 `--auto-rollback` 在更新后核验服务健康、GB 注册和视频帧增长，失败时恢复旧程序。[服务升级与自动回滚](update.md)

使用有权写入程序所在目录的本机账号，从安装目录运行命令。先备份当前 YAML。默认使用项目 GitHub 最新稳定 Release，指定版本可用 `update --tag v1.2.3`，将示例替换为已发布的标签。需要从设备访问 GitHub API 及发行文件下载服务器。开发构建可从 Actions 手动下载。[项目发行页](https://github.com/Timskt/StreamBridge/releases)

```sh
./streambridge update --config configs/gateway.local.yaml
./streambridge version
./streambridge validate --config configs/gateway.local.yaml
```

程序按当前系统、架构和版本类型（标准版、Lite-Web 或 Lite）选择发行包，核对同一 Release 的 `SHA256SUMS` 和候选程序版本。升级只替换程序文件，前一个程序保存在同目录的 `.previous` 后缀文件中。重复安装相同内容会保留备份。手动升级时用相应服务管理器重启进程。Windows 文件被占用时先停止服务再更新。验证配置和点播后再结束维护。

回退使用 `./streambridge rollback`，Windows 使用 `.\streambridge.exe rollback`。命令将程序与上一份备份互换。如果旧版本无法读取新配置，同步恢复备份的 YAML，再执行 `validate` 并重启服务。升级期间由同目录 `.update` 工作目录排他。异常中断时先检查程序、备份及工作目录中的 `running` 文件，保留可恢复副本。

## 可选云台控制

确认设备已启用 ONVIF、账号具备 PTZ 权限、现场允许移动，并核对该型号的方向和速度范围后，再在对应源上启用 `onvif`。`endpoint` 指向设备服务，凭据单独配置。`profile_token` 留空时选择首个带 PTZ 配置的 Profile。

- 平台通过 SIP MESSAGE 发送 MANSCDP `DeviceControl`。网关校验 `PTZCmd`，把水平、垂直、斜向移动、变焦和停止转换为 ONVIF `ContinuousMove` 或 `Stop`。
- `speed_scale` 控制速度比例，`request_timeout_seconds` 限制单次请求时间，`move_watchdog_seconds` 到时自动停止。默认值分别为 0.5、5 秒和 2 秒。收到停止指令后取消看门狗并调用 `Stop`。
- SIP 200 表示已收到消息，执行结果见后续 `DeviceControl` 响应 MESSAGE。预置位、录像、报警、布防、聚焦和光圈等命令返回 `UNSUPPORTED_CONTROL`。

## 运行状态与排障

打开「流拓扑」，从视频源沿原画、滤镜或虚拟通道找到目标。摄像机和 GB 目标显示实时采样，RTSP、SRT、WHIP 显示配置路由。共享目录和独立注册的同一虚拟通道共用一条处理分支。编辑者可点对应节点进入配置。

点「链路详情」，按点播编号或处理分支查看同一时段的输入、编码和 GB 本机写出。若输入正常、编码变慢，检查编码进程的 CPU、队龄与跳帧。若只有一个目标写出变慢，点「点播诊断」核对该会话的首帧、慢写和恢复记录。0.0 fps 表示该窗口内测到零帧，「暂无采样」表示缺少可比较的数据。平台侧需另核接收与解码。点播结束或重启后原编号被复用时，详情回到视频源。

运行状态的健康评分由网关按来源状态、注册状态和当前告警计算，范围 0–100 分。输入或输出停帧每项扣 30 分，首帧或关键帧等待扣 20 分，输入重试、注册重试或队列溢出扣 15 分，丢包扣 5 分。来源和目标本身的状态也会扣分，完整规则见 [Snapshot.Score](../internal/status/export.go)。

### doctor 脱敏自检

在目标主机上运行只读自检。命令检查配置、schema 版本、运行时架构、本机网络接口、配置目录磁盘空间、FFmpeg 编码器清单以及 RTSP、SIP 和 RTP 配置摘要。报告省略配置里的设备标识、路径、URL 和凭据。JSON 包含本机网卡名和地址。检查完全在本机完成。

    ./streambridge doctor --config configs/gateway.local.yaml
    ./streambridge doctor --config configs/gateway.local.yaml --json > doctor.json

文本与 JSON 分别展示已声明的条目和按开关启用的条目。原有 JSON 汇总字段仍在 `configuration` 下，新增 `configuration.enabled` 用于同时考虑输出、来源和虚拟通道的启停，拼接还考虑其摄像机是否停用。定时注册与暂停点播目标各有计数，时段和平台注册结果需在运行状态查看。同一注册的 Catalog 虚拟通道只计入通道数，独立注册才计入 GB 目标。录像汇总沿用既有口径，`recording_sources` 与 `recording_limit_mib` 按录像自身开关统计，循环、事件和缓存容量包含已保存的停用模式。`enabled` 下的录像及预算均按启停过滤。

`configuration.settings_valid` 表示配置通过参数校验。`configuration.valid` 还要求当前版本和配置所需的本机能力通过静态检查。配置无法读取或预检失败时返回非零。只使用原画转发的配置可以在没有 FFmpeg 的主机上通过。`runtime.web_supported` 和 `runtime.filters_supported` 分别表示当前版本包含工作台和滤镜。Standard 支持两者，Lite-Web 带轻量工作台，Lite 为命令行轻量版。

`configuration.web_required` 为 `true` 时，配置要求用 Standard 的 `run --web` 加载。此项涵盖工作流部署、已启用的 MQTT 工作流路由与变量直写，以及变量持久化。有工作流部署声明时，另用 `validate` 检查工作流定义。

FFmpeg 清单来自本机 `-encoders`。`libx264` 用于默认滤镜、拼接和 H.264 虚拟节目编码，`libx265` 用于 H.265 虚拟节目编码，虚拟节目的拷贝模式只要求 FFmpeg 可执行文件。H.264 硬件项包括 NVENC、QSV、VAAPI、RKMPP、VideoToolbox 和 V4L2 M2M。各版本都可报告宿主机清单。`ffmpeg.runtime_tested` 在自检中为 `false`。驱动、设备权限、编码实际出帧和接收端播放需另行验证。

### 流量和兼容性

随网关启动工作台后，打开「运行状态」。页面每 5 秒刷新，也可点「立即刷新」。页面显示 0–100 的健康评分，该分数只汇总已采样的输入/目标状态和告警，不能替代接收端解码验收。按源查看最近一帧、当前会话、累计重试、累计丢包、关键帧请求、队列溢出和超预算大帧提示。按目标查看注册租约、已确认会话数、排队帧数、累计写出视频帧数和最近写出时间。滤镜目标持续会话采样至少 10 秒后，还会把目标实测写出 FPS 与输入 FPS/滤镜 FPS 上限比较；低于预期 60% 时显示处理吞吐提示。滤镜 FPS 为 0 时按源输入 FPS 估算。多个会话的写出数合计到该目标，重建源或目标时对应计数重新开始。输入码率统计所选音视频 RTP 载荷，输出码率统计本机已写出的 PS 字节，单位 kbit/s。

工作台显示采样到的编码、位深、分辨率和 GOP 估算。HEVC/Main10 需要核对终端的解码能力。丢包、队列溢出和最大帧间隔为累计或历史观察值。

### 诊断文件与监控接口

工作台点击「下载诊断」可获取 JSON。无界面部署可单独开启文件输出。

```sh
./streambridge run --config configs/gateway.local.yaml --diagnostics-file gateway.diagnostics.json --stall-seconds 5
```

开启工作台或诊断文件后，每秒采样一次。`samples` 最多保留 120 次，`incident` 保留最近一次新告警前约 30 秒和之后约 30 秒的记录，直至下一次新告警或进程退出。每个窗口另有 16,384 条源和目标记录的总预算，规模较大时保留时间缩短。`playbacks` 单独保存最近 64 次点播。下载和文件导出在同一份报告内对源、目标、设备、滤镜分配一致的代号。在线状态、指标和告警通知仍使用真实标识。

文件启动时创建，约每 10 秒和正常退出时替换。重启前如需保留上次记录，请先复制文件。systemd 模板启用了 `ProtectSystem=strict`，在 `ExecStart` 命令中追加 `--diagnostics-file /var/lib/streambridge/gateway.diagnostics.json` 可使用服务状态目录。低配闪存设备可改用 `RuntimeDirectory=streambridge` 与 `/run/streambridge/` 作为临时存储。另可用 `--log-file` 在受限目录启用限额事件日志。[日志配置](logging.md)

预警阈值 `--stall-seconds` 范围 1–3600 秒，默认 5 秒。长 GOP、低帧率设备应覆盖正常等待时长。该值控制告警，断流重连由 `read_timeout_seconds` 控制。告警出现记录警告日志，恢复记录信息日志。`first_frame_wait` 表示确认后仍未写出首个视频帧，`output_stalled` 表示已有视频写出后停顿，`input_stalled` 表示输入帧停止更新。可在记录中核对 `first_frame_wait_seconds`、`video_gap_seconds`、`queued_frames`、`video_frames` 和 `pts_90k`。时间戳以 90 kHz 计，输出保留低 32 位，回绕和 B 帧重排需结合帧数判断。

活动会话的 `first_video_ms` 记录 ACK 到本机写完第一个视频帧的毫秒数，UDP 在 ACK 前就已发出时记为 0。`max_video_gap_ms` 记录两次视频帧写出之间已经结束的最长间隔，包含采样间隙中发生的短暂停顿。正在持续的停顿看 `video_gap_seconds`。同一目标有多个活动会话时，各项分别取最大值。值为 0 的字段在 JSON 中可省略，关闭会话后可回看历史采样。Prometheus 对应指标为 `streambridge_first_video_seconds` 和 `streambridge_max_video_gap_seconds`，单位均为秒。解码耗时和播放器缓冲需在接收端另测。

在 `run --web` 所在主机用同一监听地址 GET 以下接口。所有请求使用 `Authorization: Bearer <工作台登录码>`。采集器可配置 Bearer 凭据文件，指向 `--web-code-file` 生成的临时文件或独立的 `--web-login-file`。默认临时码随进程重启更换。

| 路径 | 内容 |
|---|---|
| `/api/health` | 服务运行、各源拉流或按需待机、各 GB 目标已注册或处于计划外且无当前告警时返回 200，其余返回 503。响应还包含 `health_score`、`uptime_seconds` 和不含凭据的来源/目标状态摘要，便于轻量探针判断停流、备用源和注册状态。 |
| `/api/status` | 当前状态、资源、输入和目标采样、告警、最近点播、未匹配与超长 INVITE 次数。 |
| `/api/metrics` | Prometheus 文本格式，如 `streambridge_video_fps`、`streambridge_kilobits_per_second`、`streambridge_queued_frames` 和 `streambridge_registered`。 |
| `/api/diagnostics` | 最近采样与异常前后记录，格式与诊断文件相同。 |
| `/api/snapshot?source=camera-1` | 获取下一可解码关键帧的 JPEG。取滤镜画面时用 `source=camera-1%2Fbrowser-h264`。需要 FFmpeg，单次超时 9 秒，同时只处理一次截图。 |

需要汇总多个节点时，可在运维机编译源码中的 `tools/fleet`。工具通过本机回环、已有 SSH 隧道或收集的诊断文件做只读巡检，支持定时任务使用 JSON 输出。节点可指定 `observer`、`read_only` 或 `editor` 角色进行核对，报告区分整机和获准画面范围。[多节点巡检说明](https://github.com/Timskt/StreamBridge/tree/main/tools/fleet)

用 `fleet watch` 记录 30 分钟的网关资源和媒体时间线时，沿用 `/api/status` 和 `/api/diagnostics`。采样逐行落盘，连接中断会留下缺口。Windows 可让独立计划任务直接轮询网关回环接口，并对照任务或服务历史核查进程退出和端口拒绝的原因。[连续故障证据](../tools/fleet/README.md#连续故障证据)

### 平台播放地址返回 403 或无视频

1. 在平台重新获取当前设备、通道的播放地址，记录点击时间、HTTP 状态、浏览器和播放器版本。HTTP 403 时先查平台鉴权、签名时效和通道映射。若同时没有新的 INVITE，核对平台是否复用已有会话或尚未向网关发出点播。切换设备后需使用新设备的播放地址。排障记录只保留脱敏路径。
2. 进入「点播记录」，按时间核对 `stage`、`sip_status` 和 `reason`。`unmatched` 查来源、平台注册身份和有效时段，`sdp` 查传输方式和 PS/90000，`media_ip` 查媒体接收地址授权，`rtp_unavailable` 查本地端口和会话上限，`ack_timeout` 查 ACK、双方 tag、CSeq 及 NAT 回程。
3. `playbacks[]` 的里程碑均从收到 INVITE 起算，单位毫秒。按 `sdp_ms`、`answer_ms`、`ack_ms`、TCP 的 `connected_ms`、`keyframe_ms`、`first_video_ms`、`second_video_ms`、`last_video_ms` 和 `closed_ms` 定位延迟。UDP 可能在 ACK 前写出。这里的首帧时间与上文目标汇总中从 ACK 起算的 `first_video_ms` 起点不同。
   点播详情的 `contact_mode` 区分注册映射、心跳映射和配置地址，`response_route` 区分回到请求源端口（source）或不同的 Via 端口（via）。`response_retries` 是 200 重发尝试次数。发生 `ack_timeout` 时，`ack_datagrams` 记录等待期间整个 UDP 监听口收到的 ACK 报文数，零值省略。为零时先查平台是否收到应答和 ACK 回程，有报文时核对并发点播、来源、双方 tag 和 CSeq。全局 `received_acks` 包含重复和错配报文，确认成功的对话数看 `confirmed_calls`。
4. 当前点播先看距视频写出（video_gap_ms）、距音频写出（audio_gap_ms）与本次 TCP 写入已用（tcp_write_ms）。视频等待持续增加时，对比音频包数是否还在增长、TCP 是否仍在写、来源帧率与编码分支排队。只有一帧时尚无相邻帧间隔，低帧率输入需结合实际帧周期。首帧后检查 `video_frames` 与 `max_video_gap_ms`，并对照 `queue_peak_frames`、`max_tcp_write_ms`、`tcp_slow_writes`（单次写入至少 100 ms）和 `recoveries`。`video_pts_90k` 为显示时间戳，B 帧可使 `reordered_pts` 增加。解码时间戳 `video_dts_90k` 出现倒退时查看 `dts_regressions`。`audio_lead_ms` 采样写音频时的音频时间戳减最近视频 PTS。
5. `external_decode` 为 `unknown`，平台收流和浏览器显示需独立验证。检查平台实际输出的封装、编码与位深，核对播放器解封装、MSE 支持、硬件解码、自动播放策略及控制台错误。HTTP-FLV 地址应由兼容播放器打开。对照原始输出和应用页面持续解码的帧数与播放时间，观察缓冲增长、追帧及场景动作。

### 黑屏或只出一帧

1. 记录从点播到 ACK、从 ACK 到第一幅可解码画面分别用了多久，使用带秒钟或持续动作的画面。若只有开头黑屏，先对照 GOP 时长。例如 25 fps 且每 50 帧一个关键帧，中途点播可能等近 2 秒。低延迟场景可在摄像机端缩短 GOP，同时关注关键帧增加带来的带宽开销。
2. 首帧后若停住，记录持续时间、声音是否继续以及断开重开前后的会话数。每隔几秒查看源的「最近一帧」和各目标写出计数。源帧龄持续增长时查输入和重连；源在更新、单个目标队列变长时查带宽、ACK 和接收端读取；源和写出计数都在增长时，在平台收流处核对 RTP 序号、视频时间戳、解码帧和画面内容。
3. 核对另一个目标同时播放的情况。区分有无关键帧、收到后能否解码、后续帧时间戳和实际内容能否持续变化。统计多次点播的失败次数和最长中断。HTTP 成功、首包及本机写出计数分别只能说明对应环节。模拟测试数据见[架构与性能](architecture.md)。

### 点播处理耗时

GB 使用 TCP 时，可以在「点播记录」展开仍在传输的点播，点击「查看 TCP 状态」。若应用队列为空但播放卡住，分两次手动读取并对照采样时间、帧数、重传和接收窗口。Linux 可查看仍在等待发送的字节，Windows 可查看已发出且待确认的在途字节。对端通告窗口为零时核对平台是否持续读取。[字段及读数时效](playback-timeline.md#按需-tcp-观察)

在「点播记录」展开单次邀请，查看有接收时间的视频帧。处理阶段从网关收到帧到 PS 封装完成，包含滤镜处理和等待。排队阶段从发布 PS 到该会话准备写入，写入阶段包含 RTP 分包和发送。各段峰值可能来自不同帧。最长间隔后的帧单独显示三段耗时，便于判断堵塞环节。该帧耗时不会覆盖上游断流期间的空白。没有原始接收时间、占位或未成功写出的帧不计入耗时样本。接收端解码和渲染需在播放器侧测量。

### 资源监控

采集至少两次后，用时间滑块或方向键查看同一次采样中的 CPU、内存、句柄、编码队列与预览负载。图表竖线指向所选时间，缺少读数时显示「暂无数据」。进程详情和预算始终显示当前状态，峰值、变化与导出仍覆盖所选时段。点「回到实时」跟随最新采样。采样被淘汰或移出时间范围后自动恢复实时显示。间隔超过 12 秒算一次采样中断，切换标签页或锁屏也可能导致中断。

在预览、点播或滤镜切换前点「标记基线」，本标签页以最近一次采样作为起点。选择最近 5、15 或 60 分钟时，图表和「导出采样」使用基线与所选时间范围的交集。点击「清除基线」可重新查看之前的采样。锁定、检测到运行时长回退或基线样本被淘汰时自动清除标记。变化值为所选范围最后一次读数减去第一次读数，缺少任一端点时省略。对比预览或点播前后时，先等编码进程退出，再检查工作集、私有内存、Go 堆和句柄各自的变化。

网关随服务开启工作台后，从「监控 → 资源监控」查看趋势。工作台在可见的监控页面每 5 秒取样，当前标签页最多保留一小时、720 份数值，锁定工作台后清空。缺测或刷新间隔超过 12 秒时曲线断开。GC 停顿曲线按相邻采样累计值相减，跨断点或计数回退时留空。编码侧按 PID 汇总当前排队帧数、自适应进程数和已出首帧分支的最大处理延迟。处理延迟从网关收到帧算到编码发布，接收端播放延迟需另测。网关收到请求才读取进程指标，一秒内的多个读者共享采样。首次请求尚无 CPU 时间差，等待下一次刷新。进程 CPU 按占满一核为 100% 计，整机 CPU 按所有核心合计 100% 计。

「滤镜与虚拟通道」按共享编码器显示输入和输出帧率、处理延迟、最长间隔、输入队列、自适应选帧状态与未与输出时间线配对的帧数。该帧数包含自适应分支里配置的固定限帧，不能当成摄像机丢包。虚拟通道以 source#channel 标记。子进程与网关分别统计，Go 堆、运行时和常驻内存有重叠。系统未提供的计数可能为空。输入稳定但编码输出变慢时，先看该分支的 CPU、输入队龄与编码名额。输入达到 8294400 像素时首次启动即启用自适应选帧，启用本身不代表已发生丢帧。选帧应用在隐私遮罩等图层之前，保留帧仍执行完整滤镜。仅某个接收端变慢时，查看点播记录的 TCP 慢写和[队列统计](queue-observability.md)。实现成本与验收见[实时滤镜处理](filter-processing.md)。

### 拥塞和内存排查

1. 记录同一时间段的输入帧率、丢包增量、各目标排队帧数、队列溢出增量和实际收帧间隔。仅慢端出现积压时，先核对上行带宽和接收端读取速度。`queue_max_ms` 约束应用队列，TCP 内核缓冲中已发送的数据仍会到达播放器。单帧写入超过 5 秒后该会话关闭，平台可重新点播。
2. 观察恢复时是否等到携带参数集的关键帧。支持 PLI/FIR 的相机可设 `keyframe_request: auto`，核对关键帧请求数和相机响应。运行状态中的关键帧请求为 RTCP 成功提交次数（含重试）。重试统计每轮第 2、3 次尝试，含写入失败。用满 3 次的轮数表示重试预算已用完，最后一次仍有可能起效。对应指标为 streambridge_keyframe_requests_total、streambridge_keyframe_retries_total、streambridge_keyframe_write_errors_total、streambridge_keyframe_full_rounds_total。请求仍受每秒一次的限制。若摄像机未响应，恢复时间取决于下一自然关键帧。
3. 在相同码率和并发下反复点播，比较预热后的 RSS、进程套接字、活动会话和停止点播后的趋势。Linux 可用 `ps -o pid,rss,nlwp -p <PID>` 和 `ls -l /proc/<PID>/fd`，Windows 可用 `Get-Process -Id <PID> | Select-Object Id,WorkingSet64,HandleCount`。按需拉流会等 `idle_timeout_seconds` 后断开输入，常驻模式继续拉取。另计 Web、SIP 及监控客户端的连接。
4. sipgo 通过 UDP 缓存已完成的事务，用于响应重传。当前 Timer J/L 约为 32 秒。停止点播后等事务到期再对比存活堆。Go 运行时保留的堆页和全进程共享的空闲 PS 载荷（最多约 2 MiB）也会计入 RSS。可用[复测命令](architecture.md#复测方法)在本机模拟器中跟踪 GC 后存活堆、goroutine 和端口回收。

### 常见状态

| 现象 | 检查顺序 |
|---|---|
| 已注册，摄像机显示「按需待机」 | 检查 `on_demand`。按需模式下空闲待机属正常现象。TCP 点播要等匹配的 ACK 才会激活订阅。 |
| 反复「重连中」或最近一帧持续变旧 | 查脱敏的 RTSP 错误、路径和账号权限。检查摄像机视频是否停发。若丢包持续增长或网络限制 UDP，可试用 `rtsp_transport: tcp`。累计丢包包含音频和视频，单独丢音频包不会中断视频。 |
| 「等待关键帧」时间过长 | 检查摄像机 GOP 间隔。首次连接、重连或视频序列中断后，网关等待随机访问帧。源就绪后，新会话默认 `stream_mode: auto` 等下一关键帧，`main` 立即发送后续帧，首个关键帧前可能花屏。两种模式在队列溢出后都需等关键帧恢复。 |
| 「注册中」持续过久或「注册重试中」 | 检查 SIP 监听端口、双向 UDP、`server`、`domain`、注册标识及 Digest 凭据。关注注册剩余时间，结合日志区分注册、续期和心跳失败。 |
| 平台请求被拒绝 | 核对 SIP 来源 IP 和 From。Request-URI、To，以及 DeviceControl XML 中的 DeviceID 均应指向同一目标。其他字段能唯一定位目标时，允许来源端口变化。若返回 `400 Bad SDP`，检查 PS/90000 负载类型和媒体目的地址是否在授权范围内。 |
| 已注册但点播中断 | 核对 INVITE 应答 Contact、NAT 映射、Call-ID 和双方标签。平台需在 5 秒内用相同 INVITE 序号回送 ACK。UDP 检查本地 RTP 端口范围，TCP 检查主动连接角色、出口网卡和接收端防火墙。TCP 连接和每帧写入各有 5 秒超时。 |
| `503 RTP Unavailable` | 检查 UDP 端口是否耗尽、媒体网卡能否绑定以及 `max_sessions` 是否已满。状态页按已收到 ACK 的会话计数，等待 ACK 的会话可能已占用名额。 |
| 仅个别目标卡顿，溢出持续增加 | 核对上行带宽和平台接收速度。短时突发可适当增加队列预算，持续拥塞时降低摄像机码率或减少并发。 |
| `CAMERA_CONTROL_FAILED` | 检查设备返回的服务地址和配置端点的协议、主机、端口是否一致，确认 Profile 含 PTZ 配置、设备声明连续速度范围，且账号具备 HTTP Digest 和 WS-Security 所需权限。检查设备和网络日志时避免记录 SOAP 正文。 |

## 历史容量实测

以下为**旧版本**的历史数据。该历史部署尚未升级到当前版本。实测使用 Ubuntu 22.04、Intel Core i7-10700K、amd64、关闭 CGO。单个 StreamBridge 进程通过 RTSP/TCP 拉取一路 H.264 1920×1080、25 fps 视频和 G.711 A-law 音频，同一 SIP 注册服务器上的两个设备标识分别接收独立的主动 TCP 媒体会话。

CPU 使用率以单个逻辑 CPU 为 100%，带宽来自 Linux TCP 套接字计数器。播放和解码运行在其他进程中。

| 活动输出数 | 样本数（每秒 1 次） | 平均 CPU | 平均 RSS | 采样峰值 RSS | 输入 | 合计输出 |
|---|---:|---:|---:|---:|---:|---:|
| 0 | 19 | 1.05% | 15.08 MiB | 15.57 MiB | 5.95 Mbit/s | 0 |
| 2 | 50 | 1.65% | 15.08 MiB | 15.52 MiB | 6.11 Mbit/s | 12.22 Mbit/s |

实际容量受编码、码率、队列占用、网络和处理器影响。评估新部署时，使用目标板、实际摄像机参数和预期并发点播数测量。历史点播与协议验证范围见[协议与兼容性矩阵](protocol-matrix.md)。

## RTSP 输出、滤镜和动态叠加

以下为可独立运行的纯 RTSP 示例。为运行账号提供三个环境变量。加入已有 GB 来源时，只需把 `rtsp_outputs` 放在该来源的 `targets` 同一级。

```yaml
rtsp_listen: 127.0.0.1:8554
sources:
  - id: camera-1
    url: ${CAMERA_RTSP_URL}
    on_demand: true
    rtsp_outputs:
      - path: /live/gate
        username: ${READER_USERNAME}
        password: ${READER_PASSWORD}
      # - publish_url: ${UPSTREAM_RTSP_URL}
```

- 拉流路径 `path` 全局唯一，按路径配置 `username` 和 `password`。在播放器中选择 RTSP/TCP，主机为网关的监听 IP，端口 `8554`，路径 `/live/gate`，按提示提供 Digest 凭据。默认地址只供本机访问。服务端等待首个关键帧后返回含参数集的 SDP。新读者等待关键帧时，已有读者继续收帧。
- 每项只能选 `path` 或 `publish_url`。主动发布使用 RTSP 或 RTSPS，凭据可由完整地址变量或独立字段提供。地址需唯一。连接失败时退避重连，源格式变化或断流后重新 ANNOUNCE。主动发布会产生持续订阅，评估按需休眠时要计入这条输出。

### 画面处理与隐私保护

标准版从 `PATH` 查找 FFmpeg，也可通过 `STREAMBRIDGE_FFMPEG` 指定绝对路径。先用 `doctor` 核对编码器列表。配置了模板时，启动和试运行会检查编码器与素材，实际处理进程在有订阅时启动。同源同模板的 GB、RTSP、SRT、WHIP 和预览共享一次 H.264 编码。`mute: true` 关闭该分支的 G.711。原画 WHIP 可发布 H.264/H.265，并在源音轨为 8 kHz 单声道 G.711 A-law 或 μ-law 时发布对应音轨，滤镜分支仍以 H.264 为输出目标。

1. 在「滤镜模板」新增或导入 JSON 模板，选择预览与分配的摄像机。图层自上而下处理。文字、时钟、图片、遮罩、矩形框、马赛克、模糊和裁剪可用画布定位。受控本地视频可作为全屏有限时素材插播，素材结束后回到摄像机画面。坐标相对当前图层的输入画面，按轴选择像素或百分比，再选锚点。裁剪、马赛克、模糊使用偶数像素坐标和尺寸。旋转、镜像、亮度、对比度、饱和度、锐化、降噪、去雾的顺序会改变结果。
   滤镜页提供 13 个一键草稿用途，包括清晰增强、自然/黑白色彩、水平镜像、降噪、去雾、720p 降噪去雾、文字/时间/Logo 水印、JSON 数据、整帧隐私遮挡和低码率。选卡片只创建可编辑副本，不绑定目标、不启动编码器；图片/字体与编码器需按当前网关检查。
   4K 转 720p 时，选「720p 降噪去雾」或将「缩小画面」拖到降噪、去雾之前。YAML 图层可写 `{type: resize, width: 1280, height: 720}`。宽高均为 16–8192 的偶数，不能超过这一层的输入宽高。请按原宽高比填写，避免拉伸。后续图层按新尺寸定位，先检查遮罩范围和字号，再分配到直播。若输入降到指定尺寸以下或后续区域越界，该分支停止输出并重试。模板最外层的宽高依然在所有图层之后生效。
2. 用拖动、缩放、吸附或数值调整位置，按需撤销、重做、复制和粘贴。按住 Shift 选择连续图层，按 Ctrl/⌘ 逐项多选，可批量显隐或锁定/解锁。组名随配置保存，拖动组内未锁定成员会同步调整其余成员和显式位置关键帧；锁定仅限当前编辑会话。启用开关随配置保存。场景设置中的「网页交互热点」只出现在工作台预览，不烧录到视频。热点需有不重叠的百分比范围和按钮名称，可切换一个已配置场景或填写受控工作流节点 ID。文字、时钟、图片和裁剪图层可配置相对同一滤镜 worker PTS 的逐轨关键帧、0–3600 秒开始偏移、循环次数和线性/缓入/缓出/缓入缓出。文字/时钟/图片支持位置与透明度，图片另支持 0.1–4 倍缩放和 ±360 度旋转，裁剪图层 X/Y 表示固定裁剪尺寸内的水平和垂直平移。不同轨道以同一媒体时钟对齐。活跃输出的 encoder 重启和输入断流恢复会沿扩展媒体 PTS 延续动画相位；有效配置换场景从新首帧计时，输出闲置后释放并在下次起播重新计时。图片缩放和旋转增加逐帧图像处理负载，临时大小受输出画布限制。文字和时钟可选 `.ttf`、`.ttc`、`.otf` 中文字体，图片可用 PNG 或 JPEG（最大 8 MiB、4096×4096）。素材放在 `STREAMBRIDGE_ASSETS` 指向的绝对目录，字段中仅写文件名。默认字体可用 `STREAMBRIDGE_FONT` 指定绝对路径。模板导出后，需在其他节点另备同名素材。
3. 需要持续遮挡的区域放在常驻图层，`mask` 必须完全不透明。调整顺序、旋转、裁剪或换源后再次核对位置。在「分配输出」为相应目标选择模板（YAML 的 `filter` 填模板 ID）。未分配的目标和原画录像继续使用原始画面。处理失败时，该滤镜分支停止输出并重试，避免泄漏原画。`placeholder_seconds` 可填 1–3600，输入中断时等待指定秒数后发送低帧率黑屏，依赖 `libx264`。填 0 关闭占位。
4. 在「H.264 编码」设置最终宽高、帧率上限、码率和 GOP。宽高均为 0 保留处理后尺寸，单边为 0 等比缩放。`fps` 为 0 跟随输入，`bitrate_kbps` 为 0 默认 2500，`gop` 为 0 时约每两秒请求关键帧。点「保存并应用全部配置」后，用「预览已应用效果」核对连续出帧。「原画对比」依次抓取两幅关键帧，滑块左侧为原画，右侧为效果，采样时刻不同。

#### 受控素材目录

Standard 手动启动 edit 或 run --web 时，未设置环境变量会尝试在配置文件旁创建独立目录，例如 gateway.yaml.assets。普通 run、validate 和 doctor 复用已有目录。部署包的显式设置优先。

普通滤镜、时段、场景图层、虚拟频道和品牌 Logo 可以直接上传并选用素材，也能从目录选择。中文名和重名文件会自动生成安全文件名，配置引用显示的实际名称。传输期间显示进度，可点「取消上传」或用键盘激活该按钮，之后可直接重试已选文件。传输完成后转为服务端校验。此时取消等待或连接中断，先刷新素材目录确认是否已入库，再决定是否重传。上传完成后仍要保存并应用。撤销选择会恢复原引用，文件保留在素材库。视频浏览器预览上限 64 MiB，实际播放还取决于浏览器支持的编码。

Standard 工作台的「画面处理 → 素材库」集中显示所有上传入口和受控目录的已有素材。可按文件名、类型和引用状态筛选。选择素材可预览图片或视频、检查分辨率和时长、复制文件名写入 YAML，并跳转到当前配置中的品牌、滤镜、场景或虚拟频道节目、片尾图、备用图引用。图片和视频缩略图在查看时生成，目录列表不会批量下载素材或启动解码。换项、离开页面和浏览器切至后台时释放预览。

多素材频道在「节目编排」中选择节目，展开「播放时段」。日期控件使用浏览器本机时区。需与外部节目单精确对齐时，可展开「指定时区偏移」直接填写带秒和时区的 RFC 3339 时间。选择「按日历重复」可设置独立的 IANA 时区、跨午夜时间、星期和例外日期。日期范围与日历时段取交集。频道有播放需求但所有节目均在时段外时，优先显示已配置的备用图。限时图片不能兼任备用图或片尾图。详见[虚拟直播频道](virtual-live.md)。

通过「添加直播节目」把网络摄像机或拼接混入节目单，在「播放结束」选择「切到直播源」可继续播摄像机。受保护的来源需为每条直播节目和片尾选用带常驻遮罩的输入滤镜。保存并应用后，可在「预备与直播」按需打开直播节目预备画面，确认后点「切到预备节目」。预备使用低清无音轨预览，正式输出按已应用的画幅与音轨继续。关闭或切换预备会释放预览连接。只开预备时正式频道保持原状态。没有摄像机时，可从「新增来源」选「虚拟测试信号」或「空白场景画布」。频道可设置纯色、彩条或运动测试图，再用自己的 RTSP 路径或 GB 目标验证。

「预备与直播」下方的节目时间线可以放大，选中片段只更新预备节目。右侧「插播一次」暂时替换共享频道主体，结束后恢复原位置和暂停状态，值守人员也可提前点「结束插播」。指定位置时，展开「跳转到本轮时间」输入毫秒值。节目属性可分别设置淡入与淡出。打开「输出图层与场景」可按共享模板检查图层、规则状态和关联输出，点名称可定位到对应配置。正式预览显示频道主画面。另用分配该模板的实际 RTSP 或 GB 接收端检查叠加效果。按计划或条件插播图层请在图层属性中配置「出现规则」。[节目控制](virtual-live.md#vl-06-导播台与动态画布) · [出现规则](scene-director.md#出现规则与插播验收)

多人值守时使用「独占导播」。其余编辑者可准备画面，再等持有者释放或确认接管。紧急备用需要确认接管和切换。页面可见且留在该频道导播台时自动续期。退出、离页或关闭浏览器时尝试释放，断网后按两分钟租约到期。防误触用「锁定操作」，仅影响本页。

区分「当前草稿」「已保存」和「运行中」引用。要删除文件，先更改或解除引用，再保存并应用。服务端通过工作台配置锁和运行配置锁检查磁盘与运行引用，磁盘配置无法解析时拒绝删除。其他浏览器未提交的草稿不在服务端保护范围内。全局只读账号可以查看目录与素材，按通道授权的账号没有目录权限。

将 `STREAMBRIDGE_ASSETS` 设置为服务账号可写的绝对本地目录。Web「图层属性」中的受控素材面板可选择并通过 `POST /api/assets/import?file=...` 导入 PNG/JPEG、MP4/MKV/TS、UTF-8 `.txt`、JSON 对象和字体文件。导入用原始文件流、认证同源和类型上限，先写根目录内临时文件，校验、同步后原子发布，不覆盖同名文件。图片最多 8 MiB 和 4096×4096，视频最多 256 MiB、文本和 JSON 最多 1024 字节、字体最多 8 MiB；整个目录最多 1 GiB 和 128 个文件。符号链接和非普通文件拒绝，所有错误响应不泄露本机目录。GET/HEAD `/api/assets/content?file=...` 可读图片和单 Range 视频内容，视频读取并发上限 2、超时 30 秒，ffprobe 元数据缓存最多 32 项/30 秒。

视频候选需单独点「检查视频属性」。工作台的「浏览器预览视频」会读取最多 64 MiB 到浏览器本地 Blob 并尝试解码首帧，兼容性取决于浏览器/系统解码器。它只预览素材文件，不会自动创建网关输出。可在滤镜的图层属性中引用通过检查的本地视频文件作为有限时全屏插播，播放结束后摄像机画面恢复。场景音频可选择 camera、mute、asset 或 mix。视频素材的第一条音轨转为 8 kHz 单声道 G.711，短素材尾部补静音；混音把摄像机与素材音频等幅合成。最多一个视频图层绑定到同一滤镜分支，素材在每次 worker 启动时复制到私有临时目录并重新校验。素材面板的「删除所选素材」调用认证同源 `POST /api/assets/delete?file=...`，只允许受控目录内的普通文件名，并拒绝当前配置仍引用的图层文件或品牌 Logo。删除成功后会清理视频探测缓存。

如需短时事故上下文，可在来源配置中启用 `history: {enabled: true, seconds: 30, max_mib: 64, max_frames: 5000}`。它只保留内存中的编码访问单元，按时间、字节和帧数三重上限淘汰，超过上限的单个访问单元直接丢弃。`GET /api/source-history?source=cam&seconds=10` 只返回脱敏的编码、PTS/DTS、关键帧、接收时间和字节元数据。需要导出回放时，使用同源认证的 `GET /api/source-history/replay?source=cam&seconds=10`，响应为从请求窗口内下一个可解码视频关键帧开始的 `video/mpeg` PS 文件，单次输出上限 64 MiB，空历史返回 204，超限返回 413。接口只用于受控运维导出，不代表平台点播或浏览器能直接播放。默认关闭，重启后清空。

来源历史可用 offset_seconds 对齐较早时间窗。工作台可检查索引、导出 PS，或播放关键帧对齐的 10 秒窗口。支持 WebCodecs 的浏览器使用历史访问单元预览，局域网 HTTP 使用有界 FFmpeg/MJPEG 兼容路径。最近、5、10、30 秒和 1 分钟偏移均可选。预览只显示连续视频帧，不包含音频，回放结束会关闭订阅或解码进程。

虚拟通道状态可通过认证的 `GET /api/virtual-channels` 查看。响应按来源列出 channel ID、裁剪/输出几何、filter、active/PTS、录像状态和目标注册状态。GB target 可独立配置在虚拟通道，也可在主来源 target 的 `virtual_channels` 列表中共享注册并发布多通道 Catalog。后者的状态仍能映射回关联的虚拟通道。虚拟通道还可以声明 `rtsp_outputs`，这些路径直接读取 crop variant，保留普通 RTSP 输出认证和会话限制，不重复拉取摄像机。录像可独立启停，目录、容量和事件窗口变更需要重启。完整配置和验收范围见[虚拟通道](virtual-channels.md)。物理 ONVIF PTZ 仍未绑定到虚拟通道。

## 本机虚拟 RTSP 测试源

三个版本都可启动仅在回环地址监听的 RTSP/TCP 测试摄像机，用于验证网关输入、PS 扇出和预览链路。

```sh
streambridge test-source --listen 127.0.0.1:8090 --rtsp-listen 127.0.0.1:8554
```

RTSP 路径固定为 `/test/live`。默认循环内嵌 320×180、10 fps 的 H.264 Constrained Baseline 合成视频。支持 Bearer token 或 Digest 用户 `streambridge-test`，Digest 密码为当前运行 token，最多 4 个客户端。关闭时会回收会话、发布协程和监听端口。内嵌视频可独立于 FFmpeg 运行。

Standard 可用 `--rtsp-fault` 按指定帧丢弃音频包、丢弃视频包、交换分片、跳时或断线后恢复。该模式增加 PCMA 音轨，要求 HTTP、RTSP 均在回环地址监听，最多 32 个事件，到时自动退出。用认证的 `/telemetry.json` 核对注入次数，结合接收端实解和网关丢包计数判断恢复情况。[示例与复测](test-source.md#standard-回环故障演练)

Standard 的 Workflow 使用 Web 工作台与认证 API 配置版本化有界 DAG、条件、白名单表达式脚本、手动/HTTP/周期/日历/告警触发、重试、去重、防抖、冷却、隔离回放和有界执行历史。只有启用自动触发时才保留调度协程和唤醒定时器，空闲时退出。脚本无文件、网络、进程或设备权限，动作限于变量、录像和场景白名单。网关 MQTT 可接 overlay、recording 和 scene，外置 telemetry adapter 可将 RabbitMQ、WebSocket 与工业数据通过受限 HTTP 或 MQTT 入口送入工作流。完整定义、限制和回归见[工作流文档](workflows.md)。

MP4、MKV 和 MPEG-TS 需通过 `POST /api/assets/probe` 显式检查，单次最多 5 秒、最多 256 MiB、4096×4096、60 fps、10 分钟和 64 Mbit/s。将 `STREAMBRIDGE_FFPROBE` 指向可信的本机 ffprobe 程序可启用视频检查。素材不接受远端 URL。视频输出层也会对私有暂存副本再次执行有界检查，保证 FFmpeg只读取受控本地文件。图片预览 `GET /api/assets/content?file=logo.png` 仅为已验证 PNG/JPEG 返回字节。上述接口均须工作台 Bearer 登录，同源写请求还要求 Origin 校验。

关键帧可用于文字、时钟和图片层的位置/透明度、图片层的缩放/旋转，以及裁剪层固定窗口内的水平/垂直平移。图片 scale 为 0.1–4 倍，rotation 为 -360–360 度。裁剪层的 X/Y 是可移动范围的归一化位置，窗口宽高不变；裁剪动画不包含透明度。每层 2–32 帧，第一帧从 0 ms 开始，后续时间严格递增，单轮最多一小时，循环次数最多 100，0 或 1 表示单次。缓动作用于当前帧到下一帧。每路活动滤镜 rendition 保留一个小型扩展 PTS 动画时钟，encoder 重启或输入断流恢复后，图层从媒体 PTS 对应的相位继续；更新关键帧/场景配置后从新时间轴起点计时，所有查看者离开后重置时钟。旋转、马赛克、模糊和隐私遮罩图层本身不接受关键帧。时间轴总览每轨只绘制一周期关键帧标记并标出总播放次数，避免循环数扩大网页节点数。若要修改持续遮罩，仍需以常驻不透明 `mask` 图层配置和验证。

`encoder` 默认 `libx264`。可选 `h264_nvenc`（同时请求 CUDA 硬解）、`h264_vaapi`、`h264_qsv`、`h264_v4l2m2m`、`h264_videotoolbox` 或 `h264_rkmpp`。VAAPI 默认使用 `/dev/dri/renderD128`，可用 `STREAMBRIDGE_VAAPI_DEVICE` 指定本机其他 render 节点。仅支持恒定量化的设备可填 `vaapi_qp: 23`（范围 1–51），同时设置 `bitrate_kbps: 0`。需用目标硬件验证驱动权限和实际帧率。

### 运行时点播管理

在「运行状态」展开目标附近的「管理点播」，或用同一来源的「批量管理点播」选择多个目标。暂停后，网关关闭选中注册身份下主通道、共享 Catalog 通道以及仍在等待 ACK 的媒体会话，并对新 INVITE 返回 480。注册、续期、心跳、Catalog 和已授权的 DeviceControl 保留。其他平台保持出流。恢复允许平台再次发起 INVITE。平台已停用或处于时段外时，仍按停用或时段限制处理。

运行操作不写配置。「使用保存的默认设置」或更改该目标的默认点播值并应用可清除临时设置。其他热更新保留临时设置，替换注册身份或重启时重新使用保存的默认值。独立注册的虚拟通道以 `来源#通道` 作为运行来源。

首先从认证 `GET /api/status` 读取各目标的 `playback_revision`、`playback_paused_default`、`playback_paused` 和可选的 `playback_override`。随后通过编辑权限和同源认证发出 JSON `POST /api/gb/playback`。以下修订号仅作格式示例，实际请求使用状态或上一次操作响应提供的版本。

```json
{"source":"camera-1","action":"pause","targets":[{"id":"platform-a","device_id":"34020000001320000001","revision":123}]}
```

动作有 `pause`、`resume` 和 `reset`。一次显式选择 1–64 个同一来源的不同目标。缺少当前版本、目标不存在、重复、同设备目标 ID 无法消歧或版本过期时，整批拒绝。响应返回每个目标更新后的点播策略，监控快照随后随采样更新。只读或受限集成账号不可直接操作此接口。

### 定时推流、场景与拼接

把下段合入一个 GB 目标。网关在所选时段注册，点播还要满足目标的点播策略。时段外状态为 `scheduled`，网关收回会话并停止注册。网关每 15 秒检查一次。省略 `schedule` 时全天注册。

```yaml
schedule:
  time_zone: Asia/Shanghai
  days: [mon, tue, wed, thu, fri]
  start: "20:00"
  end: "06:00"
```

使用 IANA 时区，起止分钟须不同。起点包含、终点排除，跨午夜按开始日归属。可用 `include_dates` 增加最多 64 个具体当地日期，用 `exclude_dates` 排除最多 64 个当地日期；每个值用 ISO `YYYY-MM-DD`，星期与额外日期按并集，排除优先。也可省略 `days` 只运行明确日期。两组日期总数最多 128。Spring DST 中不存在的墙上时间没有匹配瞬间，Fall DST 中重复墙上时段的两个实例都会匹配。[日期计划完整语义](calendar-schedule.md)。示例包含周六凌晨至 06 点前。模板的 `scenes[]` 使用同样的 `schedule`，每项还要有 `layers`。每分钟检查，所有命中的场景按声明顺序叠加在常驻图层后。切换可引起该编码分支重启并等待关键帧。常驻、场景及临时检测框合计最多 32 层。

场景导演使用同源模板中的 `director_scenes`。每个场景可以设 `trigger_schedule`，字段复用上述 IANA 时区、起止和星期约束。窗口内按该场景的优先级最多激活一次，结束后清除自动激活并恢复较低优先级场景。手动取消会抑制本次窗口，下个窗口可重新触发；冷却拒绝会在冷却截止后重试，冲突重试次数有界。监测周期为一秒，只有配置了场景告警或计划触发时才为了这些条件启动采样器。手动和集成命令通过认证同源 `POST /api/director` 调用 `status`、`trigger`、`cancel` 或 `renew`。同一源与模板的目标共享一次滤镜分支，应用场景保留输出 fanout；需重启滤镜 worker 的像素变化仍需等待安全关键帧。

「数字视角」通过模板中的裁剪场景调整已选输出。要单独调整一个目标，先给它分配独占模板。可以把常用像素区域存入 `digital_presets`，复制到其他独占模板后保存、应用，再手动调用。页面临时巡航在离页后停止。需要无人值守时，把站点和 5–3600 秒间隔保存到 `digital_cruises`，重启后从首站开始。操作遇到版本变化时，先检查草稿，再重新加载并核对已应用的绑定。[数字视角与运镜](digital-view.md)

Standard 工作台「变量中心」和认证 API 共用内置 `web`、`camera`、`business` 及已启用的自定义命名空间。默认使用 `web`，同名键在不同命名空间独立。读取示例为 `GET /api/variables?namespace=business&key=sensor.temperature`。认证编辑身份可读写，工作流可通过 `set_variable` 写入。所有命名空间合计最多 2048 项、1 MiB，单值最多 4 KiB，TTL 为 1 秒至 24 小时。变更历史合计最多 128 条、128 KiB，在 24 小时后淘汰。[声明、授权与停用](workflows.md#自定义变量命名空间)

向 `POST /api/variables` 提交同源 JSON，例如 `{"operation":"set","namespace":"business","key":"sensor.temperature","type":"number","value":27.5,"ttl_seconds":300}`。API 也支持带 `expected_revision` 的 `compare_and_swap`、带 `delta` 的 64 位整数原子 `increment` 和 `delete`。使用 JavaScript 客户端时，通过响应中的 `revision_text` 和 `value_json` 保留大整数精度。

在「变量中心 → 变量操作」可维护去重集合、先进先出队列、环形记录或滚动数值窗口。单项操作由网关原子提交。选中窗口后可查看样本数、均值、极值、总和及占用字节。工作流选择「集合与时间窗口」节点，固定操作、键和上限，可从 HTTP 或绑定集成账号的 MQTT 事件中取值。队首内容可由变量中心或变量 API 取出。[参数、授权和容量示例](workflows.md#集合队列和时间窗口)

| 查询 | 用途 |
| --- | --- |
| `GET /api/variables?view=namespaces` | 查看各命名空间用量、共享配额与持久化状态 |
| `GET /api/variables?view=keys&namespace=business&prefix=sensor.` | 按前缀查键元数据 |
| `GET /api/variables?view=keys&namespace=business&preview=1` | 在元数据中包含每个键的 JSON 摘要。每项最多 96 字节，截断时以省略号结尾。读取精确值请按单个键查询 |
| `GET /api/variables?view=references&namespace=business&key=sensor.temperature` | 编辑工作台可查询已保存工作流中引用该键的工作流 ID、名称、步骤 ID 和 `access`。固定变量更新为 `write`，阈值滞回状态和集合操作为 `read_write`。事件决定的目标键无法静态列出 |
| `GET /api/variables?view=changes&namespace=business` | 读取含到期事件的近期变更，返回 `epoch`、`cursor` 和 `gap` |

在变更查询中带上上次返回的 `epoch` 和 `after=<cursor>`，追加 `wait=1` 可等待最多 8 秒。每进程最多并发等待 8 个请求。遇到 `gap=true` 时重新查阅当前键和所需的值，再用返回的游标接续。进程重启会生成新的 `epoch`。原 `GET /api/variables?namespace=business&after=<revision>` 仍按变量修订号查询，不包含到期事件。

工作台的 JSON 文字图层填写变量绑定时自动选用 value。点击「查看绑定变量」可进入对应命名空间。已绑定文件通过变量中心更新。不同变量不能占用仅大小写不同的 JSON 文件名。使用 --watch 时，同一文件换绑会读取新变量已有值，编码分支继续运行。

JSON 文字图层可通过 `data: {field: value, variable: business:sensor.temperature}` 绑定变量。每个受控 JSON 文件只能绑定一个变量，字段固定为 `value`，文件上限为 1 KiB，可渲染字符串、数值和布尔值。写入、删除和到期会更新文件，滤镜在后续视频帧刷新文字，无需重建 RTSP 或 GB 会话。绑定到期和素材写入重试共享一个按需定时器。API 响应的 `overlay.error` 表示变量已提交而素材更新失败，工作流也会报告该动作失败。MQTT 可直接更新未绑定变量的叠字素材。要写入变量中心，可在「网络与日志 → 消息与告警 → 变量直写」添加输入，或配置工作流加工事件后写入。[MQTT 变量直写](workflows.md#mqtt-变量直写) · [变量持久化](workflows.md#持久化与资源)

可选 `branding` 配置只作用于 Web 工作台。

```yaml
branding:
  name: StreamBridge 值守台
  accent: '#00776f'
  theme: system
  density: normal
  # logo_file: logo.png
  login_name: StreamBridge
  login_title: 登录工作台
  login_description: 输入此网关的访问码。
  # login_logo_file: login.png
```

从工作台顶部「品牌」进入「品牌与外观」。可分别预览工作台和登录页。两处 Logo 都支持从素材库选择、点击上传或拖放 PNG/JPEG，也可单独替换或清除。上传需管理员及可写的素材目录，文件会按素材库规则校验。YAML 使用 `logo_file` 和 `login_logo_file` 引用同一受控目录中的文件。保存后重新打开登录页可核对公开显示内容。主题接受 `system`、`light`、`dark`，界面密度接受 `compact`、`normal`、`comfortable`。品牌色格式为 `#RRGGBB`。品牌切换不会中断媒体会话。Logo 缺失或不可读时使用内置标记。

标准版点「新增拼接画面」可把 2–4 个画面格合成为一路视频。网格使用 `columns` 排列；`layout: free` 可设置画布百分比位置和尺寸，形成画中画。重复使用同一摄像机画面时共享 RTSP 拉流及压缩访问单元接收；相同来源和延迟共用解码轨道。`tile_transforms` 支持每格裁剪、旋转、水平/垂直镜像、缩放和亮度/对比度/饱和度微调，也可配置原始输入坐标下的 `privacy_masks`。延迟格使用 `delay_seconds` 指定 0–60 秒时间偏移，同一来源的延迟访问单元在一个最多 32 MiB、4096 帧的有界缓存中共享。完整 PiP 和时间偏移示例、预算与限制见[拼接与同源回看](composite.md)。
默认 `audio_source` 为空且输出静音。填写一个画格的来源 ID 可直通该来源 8 kHz 单声道 G.711 A-law 或 μ-law，其他画格静音且不混音。默认画幅 1280×720、10 fps、1500 kbit/s，视频编码 H.264。输出上限为 2,073,600 像素和 30 fps。每个拼接源占一个转码名额，每个不同来源/偏移组合占一个解码轨道。设置 `filter_max_workers` 大于 0 时，拼接源只能直接分发。拼接会读取摄像机原画，隐私遮罩会先于裁剪和画格合成应用，任何处理或编码失败都会停止该拼接分支，不回退到无遮罩原画。真实接收端音画同步、4K 突发容量和现场环境仍待验证。

### 动态文字与业务数据

在 `STREAMBRIDGE_ASSETS` 放置 UTF-8 的 `.txt` 文本或 `.json` 对象，单文件最多 1024 字节。运行中的分支每隔至少 250 ms 检查一次。外部写入时先完成临时文件再同目录替换。工作台「更新动态文字」和 MQTT 均可更新已启用的文字图层引用的文件，引用同名文件的模板共享内容。

下面两层读取 `{"sensor":{"t":30}}` 中的数值，低于 30 时显示白字，达到 30 后显示红字。`field` 用点分隔 1–8 层对象键。`min` 包含下界，`max` 排除上界。字段缺失、阈值不满足或外部文件 JSON 格式有误时隐藏对应数据。

```yaml
layers:
  - type: text
    x: 24
    y: 24
    file: meter.json
    color: '#ffffff'
    data: {field: sensor.t, suffix: ' °C', max: 30}
  - type: text
    x: 24
    y: 24
    file: meter.json
    color: '#ff4040'
    data: {field: sensor.t, suffix: ' °C', min: 30}
```

标准版 `run --web` 的下列 POST 接口需使用工作台的 Bearer 编辑码、`Content-Type: application/json` 和与工作台地址一致的 `Origin`（如 `http://127.0.0.1:8080`）。给每个文件选择一个写入方。

| 路径 | 请求体示例 |
|---|---|
| `/api/overlay` | `{"filter_id":"browser-h264","filename":"line.txt","text":"装配一线"}` |
| `/api/overlay/data` | `{"filter_id":"browser-h264","filename":"meter.json","data":{"sensor":{"t":30}}}` |
| `/api/recording/trigger` | `{"source":"camera-1"}`。已开启事件录像时返回 202 表示触发已入队。 |

启用 `mqtt.broker` 时，配置唯一 `client_id`，账号和密码使用独立变量。订阅 `<topic_prefix>/<模板 ID>/<文件名>`，载荷直接发送文本或 JSON 对象。主题前缀默认 `streambridge`，QoS 0，队列最多 16 条，满时丢弃新消息。Modbus TCP 只读寄存器和 OPC UA 匿名 NoSecurity 数据可由源码中的独立 Python 工具写入 JSON 素材。[采集工具](https://github.com/Timskt/StreamBridge/tree/main/tools/telemetry)

### 外部检测结果与标注截图

向 `/api/detections` 同源 POST 外部识别结果。先让对应滤镜分支运行并取得输入尺寸。下例要求返回带标注的 JPEG，省略 `snapshot` 时返回 JSON。

```json
{"source":"camera-1","filter_id":"browser-h264","ttl_seconds":10,"boxes":[{"x":40,"y":60,"width":100,"height":180}],"snapshot":true}
```

每次替换整组框，最多 8 个，宽高至少 2 像素。坐标按常驻图层之后、定时场景和最终缩放之前的画面计算。`ttl_seconds` 默认 10，可填 1–60。相同框续期可复用编码器，变更、清空或到期会重启该分支。清空时传 `boxes: []` 并省略截图。每秒最多变更一次，429 时稍后重试。截图只采用标注分支的有效关键帧，跳过占位画面。等待期间模板、检测或输入变更、过期时需重新提交。

实时控制台可读取独立的检测框元数据。对已在播的 `来源/滤镜` 请求 `GET /api/snapshot?source=camera-1%2Fbrowser-h264&detection_sample=1`，取同一分支的 JPEG、`X-StreamBridge-Detection-Sample` 和 `X-StreamBridge-Detection-Width`／`X-StreamBridge-Detection-Height`。提交检测时使用同一来源和滤镜 ID，带 `sample_token`，坐标使用实际 JPEG 像素。可附带模型的 `track_id`，采用 1–64 个英文字母、数字、点、下划线或短横线，同组中每个 ID 唯一。

模型快照只复用正在播放的处理分支。网关同时最多解码一张图，等待及解码合计 9 秒，JPEG 最多 8 MiB。同一分支每秒最多签发一个令牌，同时只保留一个待提交结果。令牌最多 20 秒，从摄像机采集帧开始计时。收到结果后按设定的 TTL 读取，超时、断流、换分支和输出代次变化会使旧结果失效。矩形遮罩、马赛克和模糊区域与检测框相交时隐藏整个框。全屏素材、动态裁剪或无法校验的定时变换停止提供检测状态。元数据更新不重启编码器。[实时控制台](live-console.md#检测框和跟踪) · [推理适配器](../tools/telemetry/README.md#实时控制台检测)

## 告警、录像和其他输出

### Webhook 告警

在「网络与日志」点击「新增 Webhook 接收方」。YAML 的 webhooks 列表可单独使用，与原有 webhook 合计最多 8 个。各项共享同一字段定义，附加接收方地址必填。各启用项展开环境变量后的地址必须唯一。每个启用的接收方各有一个发送协程、队列、超时、签名和重试策略。接收慢、队满或失败仅影响本接收方。切换「暂停 Webhook 接收方」或把对应条目的 disabled 设为 true，可保留地址和签名密钥并暂停该项。修改后重启生效。

Standard 可为任意主或附加接收方设置实例内唯一的 `id`，并用 `workflow_events: true` 单独允许接收工作流通知。设置后仍接收原有健康告警。工作流按 ID 选择一个接收方。命名规则是 1–48 位字母、数字、点、下划线或短横线，以字母或数字开头。通知沿用接收方的签名、重试与补发策略，回执在运行状态与工作流执行记录间可核对。配置与权限见[工作流 Webhook](workflows.md#工作流-webhook)。

状态接口的 webhooks 数组按附加接收方配置顺序列出计数和最近 16 次结果。原有 webhook 字段表示主接收方。暂停项显示 disabled: true，并保留编号，运行状态标为「已暂停」。待发队列和最近投递记录保存在内存，失败补发可另行启用。导出时替换附加地址与密钥为按顺序编号的环境变量引用。使用配置 API 时省略 webhooks 或传 null 保留原列表，传 [] 清除全部附加接收方。编辑列表时保留对应的 _key，删除或换序时凭据随条目保留。

运行状态页的「Webhook 投递记录」按完成时间倒序显示最近 16 条结果，认证状态接口返回 webhook.recent。finished_ms 为 Unix 毫秒，elapsed_ms 从发送器开始处理到最终结果，含重试退避，排队时间单独考虑。attempts 为总请求次数，http_status 为最终 HTTP 响应码。outcome 取 sent、http_status、transport、request、encode。成功表示收到 2xx。队满丢弃看 dropped，进程退出时清空记录。工作流投递另含本机生成的 receipt，接收方地址、凭据、输入事件和响应体不写入记录。

设置 `webhook.endpoint` 后，每条新告警首次出现时在后台 POST JSON，包括注册重试、输入断流等。`timeout_seconds` 默认 5 秒，`queue_size` 默认 64，队满时丢弃新告警。配置 `secret` 时，`X-StreamBridge-Signature` 为 `sha256=` 加原始请求体的 HMAC-SHA256 十六进制值。接收服务需直接处理 POST，网关拒绝重定向。工作台显示待发、成功、失败和丢弃计数。地址与签名密钥均会隐藏，留空保留，可显式清除。

可选 `webhook.max_retries` 范围 0–3，默认 0。启用时每个事件各次投递保持相同的正文、签名和 `X-StreamBridge-Event-ID`。健康告警以正文的 SHA-256 为 ID，工作流通知以本机生成的排队回执为 ID。接收端应先验证签名，再以事件 ID 去重。传输错误或 HTTP 408、429、500、502、503、504 按 0.5、1、2 秒退避。有效 Retry-After 会延长等待，超过 30 秒或格式无效时停止重试。单个后台发送器按队列顺序投递，重试期间其他事件排队。重试数按额外请求计，失败数按最终失败事件计。关停取消在途请求与等待，尚未开始发送的事件随进程退出释放。更改后重启生效。

#### 失败补发（可选）

启动 run 时增加 --webhook-spool 和专用目录的规范绝对路径。目录需提前创建，Linux 和 macOS 用 0700，Windows 用 ACL 只允许服务身份和管理员访问。有启用的接收方时由单实例独占目录，目录无效或被占用会阻止启动。默认关闭。文件含明文告警标识及时间，需要按业务数据保护。主接收方使用槽 0，附加接收方从 1 起按配置顺序编号。暂停时保留对应槽及磁盘文件，重新启用后按现有有效期处理。调整顺序、地址或签名密钥前，先等积压清空，或停服务并归档对应的 streambridge-webhook-编号.v1。校验失败时保留文件，只停用该槽的补发，仍投递新告警。

可重试失败和被取消的在途请求进入补发队列。每槽最多 32 条、文件上限 256 KiB，满时淘汰最早排队的一条，事件生成 24 小时后失效。启动时及之后每分钟检查一次，每次选取一条到期事件，跳过尚在 Retry-After 等待期内的记录。永久拒绝或无效、超过 30 秒的 Retry-After 终止重试。进程异常结束或磁盘故障可能造成丢失或重复，接收端按事件 ID 去重。队满时未进入发送器的告警不会写盘。

工作台按接收方显示 backlog（待补发）、replayed（补发成功）、expired（已过期）、spool_errors（累计存储错误）。存储失败后会再次尝试同步，内存待补发数不能证明已落盘。检查磁盘空间、目录权限和接收方配置，避免直接删除未确认的记录。

### 资源采样

在「滤镜编码」拖动历史滑块，可查看所选时刻各分支的来源、模板、PID、输出帧率、输入排队、处理延迟、CPU 与常驻内存。下方展开项显示当前进程。分支明细限本标签页最近 5 分钟、最多 60 组，每组按 PID 去重后最多 16 个进程。超过范围仍可看汇总。名称和 PID 不随数值采样导出。首帧到达前处理延迟显示暂无数据。

在「资源监控」可对照 Go 堆对象、上次 GC 存活堆与已归还系统的堆页。堆对象中可能还有等待回收的对象。运行时申请总量包含已归还的堆页。Windows 支持时另列私有工作集，表示进程独占且当前驻留的页面。私有提交量还包含未驻留的内存，工作集则包含共享页。按相同业务负载对比基线与多轮回收结果。

展开「工作集与 Go 内存构成」可查看采样时刻的进程峰值、完全空闲尚未归还的堆页、在用堆页里的未使用空间、协程栈和近期堆分配速率。Go 保留量估算为运行时申请总量减去已归还页，与操作系统的驻留量和私有提交量口径不同。导出数值可按高峰、关闭媒体后的首次回收、后续 GC 和下轮相同负载横向对照。若工作集增长，先核对私有工作集、FFmpeg 子进程和存活堆，继续确认句柄、端点、协程和堆在多轮退订后是否回落。

在「最近点播」展开 TCP 写入失败记录，可查看出错的关键帧、普通视频帧或音频包。本帧进度包括两字节长度和 RTP 包头，按本机套接字实际返回的字节数计算。系统支持时会显示故障时的对端接收窗口、往返时延和连接累计重传。窗口为零时检查平台是否继续读流。窗口非零且重传较多时结合链路质量、路径 MTU 和平台接收日志核验。接收端解码需要独立记录。

「资源监控」分别查看网关与共享编码子进程。编码进程按 PID 去重，任一活跃分支缺少 CPU 或 RSS 样本时对应合计留空。直播与历史回放的 MJPEG 进程在「兼容预览」单独显示。所选窗口内有活跃采样时展示进程数、CPU、工作集，双画面对比合计两个进程。缺失数据留空，退出后降至零。浏览器 WebCodecs、素材探测等进程另计。导出采样仅含数值和格式版本，时间 at 为 Unix 毫秒，uptime 为秒，内存为 MiB，CPU 以单核为 100%。每标签页最多 720 条且仅保留一小时。锁定或检测到网关运行时间回退后清空。采样间隔内的短时峰值可能遗漏。

### SRT 视频发布

Standard 版可在来源下配置 `srt_outputs`，每个目标可选择原画或共享滤镜模板。接收端使用 caller/listener 角色与连接参数时，把完整 `srt://主机:端口?...` URL 注入环境变量，再引用该变量。发布端等待带 SPS/PPS 或 VPS/SPS/PPS 的随机访问帧，断连后指数退避并从新关键帧恢复。8 kHz 单声道 G.711 A-law/μ-law 会作为 MPEG-TS private-data stream `0x06`、`G711` registration descriptor 和带源 PTS 的 `private_stream_1` PES 发送。该 law/采样率/声道扩展是 StreamBridge 私有映射，接收端必须识别 registration descriptor 的 identification bytes 才能播放音频；普通播放器可能只显示私有数据或忽略该轨。其他音频格式只发送视频。Lite 和 Lite-Web 会在启动校验时拒绝 SRT 目标。

### 本地循环与事件录像

Standard 版在每个来源下可配置 `recording`。`loop_segment_seconds` 开启按关键帧切段的循环录像，`post_event_seconds` 开启由工作台按钮或同源 API 触发的事件录像。预录环形缓存受 `ring_max_mib` 限制，事件重复触发会延长后录时间。事件和循环录像都从带当前参数集的关键帧开始，使用原有 PS muxer 并尽量保留 G.711。

配置 `mqtt.recording_triggers: true` 后，向 `<topic_prefix>/recording/<来源 ID>/trigger` 发送单字节文本 `1` 触发该源事件录像。使用非保留消息，接收端忽略带 retained 或 duplicate 标志的命令。`pre_event_seconds` 和 `post_event_seconds` 分别设置事件前后时长。录像受关键帧位置和缓存上限影响。

`directory` 必须是本机绝对路径。实际文件写在该目录下每个来源的独立子目录中，目录权限为 0700，文件为 0600。每个来源分别受 `max_mib`、`max_files` 和 `retention_hours` 限制。只有文件完整同步后才以原子重命名发布 `.ps`。Standard 进程对同一录像目录实施独占锁，启动时清理 StreamBridge 遗留的 `.ps.partial`。队列溢出、环形缓存超限、磁盘配额不足和文件写入错误会更新工作台录像计数并进入 recorder 错误通道。

Linux systemd 模板配置了 `/var/lib/streambridge` 状态目录。可将录制目录设置为 `/var/lib/streambridge/recordings`。Windows 服务可将目录设置为例如 `D:\StreamBridge\recordings`，并确保运行服务身份有写权限。单源同时启用循环与事件录像时，至少需要两个文件配额。开启录像会为每路来源额外占用一个媒体订阅会话，`max_sessions: 1` 与录像不兼容。

配置 mqtt.scene_triggers 为 true 后，MQTT 只接收经过配置白名单校验的导演场景动作。主题为 topic_prefix/scene/<来源 ID>/<滤镜 ID>/<trigger|cancel|renew>，载荷最多 4 KiB 且必须是严格 JSON。trigger 需要 id、已配置的 scene、mode 与对应的 ttl_seconds。set 的 TTL 为 0，insert 和 overlay 使用 1 至 3600 秒，fault 可不设 TTL。cancel 仅接受 id，renew 接受 id 和 1 至 3600 秒 TTL。保留消息和 MQTT DUP 消息被忽略。消息进入有界队列后按顺序处理，并使用与 Web API 相同的源、滤镜和场景校验。

### WHIP/WebRTC 发布

Standard 版可在来源下配置 `whip_outputs`，每个目标可选原画或共享滤镜模板。endpoint 可包含服务商查询参数，应放入环境变量，工作台会隐藏并在脱敏导出时使用环境变量引用。发布器等待完整 ICE gathering 后 POST SDP offer，处理 SDP answer 和同源 `Location` 资源。关闭或断开会发送资源 DELETE，重连使用有界退避。

`WHIP` 原画发布支持 H.264 或 H.265 视频访问单元，需先收到含 SPS、PPS、IDR 的 H.264 随机访问帧，或含 VPS、SPS、PPS 和 IRAP 的 H.265 随机访问帧。源音轨若是 8 kHz、单声道 G.711 A-law 或 μ-law，会按 PCMA/PCMU 发布并将源 90 kHz PTS 换算到 8 kHz RTP 时间戳。其他音频格式、采样率或声道数会在会话建立前拒绝。队列过期或输入不连续时视频等待带参数集的随机访问帧，并请求上游关键帧，音频不会触发或延长视频关键帧等待。发布器按操作系统到 endpoint 选出的路由绑定本机 ICE host candidate。当前不配置 STUN/TURN，也不执行 ICE trickle。跨 NAT、需要 TURN 中继或防火墙阻断直接 ICE UDP 的路径仍需后续配置能力。Lite 和 Lite-Web 在配置校验时明确拒绝 WHIP 输出。验证覆盖 localhost fake WHIP HTTP/ICE peer 的 H.264、H.265、PCMA、PCMU、重连和资源回收，真实 WHIP 服务和外网互通仍待外部互操作验证。

### 有界工作流 API

Standard Web 工作台提供一个轻量、同步、有界的工作流入口 `/api/workflow`。它复用进程内的去重、冷却、并发和历史限制，不创建每事件 goroutine 或定时器。`GET` 返回三个受控动作节点、待处理数量和最近执行结果。`POST` 只接受同源 JSON，格式为 {"operation":"trigger","event_id":"evt-1","node_id":"set_variable","payload":{...}}。`event_id` 在十分钟内去重，载荷最多 16 KiB，历史最多 128 条。

该兼容入口保留三个受控动作节点。图编排入口 `/api/workflow/graphs` 另提供版本、条件、白名单脚本、自动触发、模拟、单步调试和隔离回放。可视化图与兼容节点共享变量、录像、场景执行边界。

在来源步骤上启用 `share_action` 后，其他工作流可通过 `action_ref` 引用这个固定目标动作。**暂停来源图仍允许调用方执行共享动作**。紧急停用时应暂停对应调用方。版本、单步模拟、权限和撤销操作见[复用已共享动作](workflows.md#复用已共享动作)。

编辑账号使用 `GET /api/workflow?view=metrics` 或在工作流页与脚本工作室按需展开统计。按集合修订和入口分组检查排队耗时、执行耗时、失败、重复及重试。最近 128 条执行和 128 条未运行记录分别计数。[统计口径](workflows.md#分入口运行统计)

MQTT 接入异常时，在同一统计面板检查主客户端和各附加客户端的状态、订阅确认、最近断线时间及计划重试。初次连接失败后每隔 5 秒重试，断线退避单次最多 10 秒。等不到订阅确认时，5 秒显示异常，累计 10 秒后重新建连。明确拒绝订阅时按 broker 权限修复后再重连。QoS 0 消息在断线期间可能丢失。[连接状态与恢复](workflows.md#mqtt-断线与恢复)

Standard `run --web` 可通过环境变量 `STREAMBRIDGE_TELEMETRY_STATUS` 和 `STREAMBRIDGE_TELEMETRY_ALIASES` 接入外置适配器的本机状态。编辑账号在「工作流 → 外置适配器」按需读取，`GET /api/workflow/adapters` 按显式别名返回最多 32 条健康与投递摘要。未启用时返回 404。[部署和状态字段](workflows.md#工作台查看外置适配器)

| 节点 | 载荷 | 说明 |
|---|---|---|
| `set_variable` | {"namespace":"business","key":"state","type":"string","value":"ready","ttl_seconds":60} | 写入内置或已启用的自定义命名空间，省略时默认 `web`。TTL 为 1 秒至 24 小时。此节点仅在 Standard 启用 |
| `recording_trigger` | {"source":"camera-1"} | 触发已启用的事件录像。录像未启用时执行结果为失败 |
| `director_scene` | 与 `/api/director` 相同的严格 JSON | 复用场景导演校验和会话保护。Lite 版本不启用 |

动作结果只返回节点、事件、尝试次数和成功状态，不回显原始载荷。重复事件返回 409，容量或并发限制返回 413/429。工作流图定义单独保存在配置旁受限权限文件中，YAML 仍负责连接器与服务配置。内置 DSL 只有字段读取、比较、表达式和白名单动作，不能访问文件、网络、进程或设备。

受控外部 HTTP JSON 输入使用 `/api/workflow/input`。它继承 Bearer 认证、Host 校验和跨站请求保护，只接受 POST application/json，请求体上限 16 KiB，顶层字段只允许 `event_id`、`node_id` 和 `payload`。`event_id` 可由 `X-Idempotency-Key` 提供，二者同时存在时必须一致。输入直接复用工作流的去重、冷却、重试、超时、并发和有界历史。重复事件返回 409，未知字段、错误类型或超限请求返回 400，未认证返回 401，跨站请求或操作越权返回 403。`/api/status` 的 `workflow_input` 提供接受、拒绝和重复计数。服务账号权限见上文。[工作流 HTTP 入口](workflows.md#http-事件入口)

以下编辑者请求演示独立动作。服务账号用 `graph.<工作流 ID>` 触发获准的已保存工作流。

```sh
curl -X POST http://127.0.0.1:18080/api/workflow/input \
  -H 'Authorization: Bearer <编辑码>' \
  -H 'Content-Type: application/json' \
  -H 'X-Idempotency-Key: event-2026-01' \
  --data '{"node_id":"set_variable","payload":{"namespace":"web","key":"state","type":"string","value":"ready","ttl_seconds":60}}'
```

主 MQTT 客户端与最多 8 个附加客户端分别配置 Broker、ClientID、主题前缀及工作流授权，每个启用项使用有界消息队列。各项可通过「暂停 MQTT 客户端」或 disabled: true 独立暂停，保存后重启生效。可选的 `tools/telemetry` 进程独立对接 RabbitMQ、WebSocket、Modbus TCP/RTU、OPC UA、串口、CAN 和受控 HTTP 模型服务。RabbitMQ 和 WebSocket 转接的固定图输入与变量发布可使用最小授权 integration 账号。直接提交独立动作及检测采样等编辑 API 仍需编辑权限。从独立服务环境注入凭据。外置进程分别管理协议连接，现场 broker、工业设备和模型服务须按实际权限和网络验证。[外置适配器配置](../tools/telemetry/README.md)
Standard 可从「配置工具 → 可移植方案包」打包脱敏网关配置、暂停工作流和选中的图片与视频。目标网关可以预检依赖和文件冲突，确认保存后按提示应用。旧版仅 YAML 的 8 MiB 方案包仍由「导出脱敏方案包」生成。容量、回滚和接口见[可移植业务方案包](solution-bundles.md)。

### 排查局域网 HTTP 预览停顿

实时单画面 MJPEG 的「节省流量」将预览限制到最高 480 像素宽、每秒 4 帧，页面载入时视口不超过 600 像素默认开启。关闭时上限为 960 像素宽、每秒 8 帧。切换将重新打开预览，作用于当前页面。若旧解码器尚未退出，工作台收到 429 和一秒 Retry-After 后会等待一秒并补试一次。正在应用的隐私编辑优先于清晰度切换。

自动选择节省流量时，持续拥塞或单张 JPEG 传输、前帧写出达到 3.5 秒，会在同一连接内降至约 2 帧/秒（最短间隔 480 ms）。降帧持续至关闭该预览，重新打开后恢复。

桌面默认清晰度下，单画面实时 MJPEG 每五个有效收帧间隔评估一次。收帧至少 400 ms，且比网关出帧间隔多 200 ms 或前帧写出耗时达到 350 ms 时记为慢帧。五次中有四次慢帧，或三次慢帧且累计积压达到 1.2 秒时，浏览器先向同源 /api/preview/rate 发送一次认证 POST，携带该预览专属的 X-Preview-ID，服务端在原请求内按最小 240 ms 间隔转发完整 JPEG，保留原尺寸和解码器。页面显示「已降低预览帧率」。仍持续积压、反馈失败或旧版缺少反馈能力时，浏览器再关闭旧请求，沿用画布和草稿开启「节省流量」。手动切换后本页按手动选择运行。历史回放、原画对比和 WebCodecs 独立运行。

实时单画面 MJPEG 预览等待首帧约 30 秒或出画后连续 10 秒无帧，以及网络中断或流意外结束时，按 1、2、4 秒退避，单次预览最多自动重连三次。手动停止会取消退避。网关以 X-StreamBridge-Preview 标记实时流，已出画的实时流收到正常结束边界时，首次重连等待 250 毫秒，后续仍为 2、4 秒，共用三次重连预算。历史回放、双画面对比及未标记的正常结束需手动重开。兼容预览的最长间隔只计算相邻两帧。连接中断或结束时，末帧后的等待达到 3 秒会单独显示。最长间隔旁显示同一帧的分段耗时。网关间隔偏长时查看输入帧率、队列与 FFmpeg 负载。前帧读取偏高时检查解码器输出，前帧写出偏高时检查 HTTP 刷新和慢连接。网关间隔稳定但浏览器收帧间隔偏长时，对照其他客户端和浏览器主线程。解码绘制包含画面变化采样。这些时段有重叠，不能相加。固定原画后再恢复会重新建立计时基线，保留已有最长间隔。该测量覆盖工作台 MJPEG 预览，GB 播放仍须在接收端验证。

实时 MJPEG 向 FFmpeg 写一个视频访问单元最多等待 5 秒，所有 PES 片段共用期限。超时后结束该次预览，重新打开即可重新订阅。等候视频帧期间不计时。实时 MJPEG 的「接收至 PS」与「预览排队」分别显示从接收至 PS 发布、从发布至开始写入解码器的窗口峰值。两项可能属于不同视频帧，缺少真实视频时间戳时省略。「前帧读取」统计读取上一个 JPEG 正文与校验边界的时间，「前帧写出」为上帧开始转发至刷新完成的耗时扣除正文读取，含封装及 HTTP 写出。浏览器在最长绘制间隔处分别报告从上次绘制结束至读完分片头、读取 JPEG 正文、解码绘制的时间。前两段包含浏览器调度与已有缓冲影响。浏览器收帧间隔还包含浏览器调度，不能单独据此推算网络延迟。实时 MJPEG 预览按两次 JPEG 开始转发之间的窗口统计送入 FFmpeg 的帧数、最大送帧间隔、最大管道写入时间和最大关键帧大小。送帧间隔包括采样时距上次送帧的时长，管道写入包括尚未结束的写入。跨窗口操作可能在多个窗口出现。送帧稀疏且写入很快时，检查输入和等待关键帧状态。写入耗时高时，对照 CPU、前帧写出及关键帧大小。解码重排和选帧会改变对应关系，窗口里的关键帧不一定就是显示的 JPEG。每个实时预览仅持有固定计数器，采样锁在管道和 HTTP 读写前释放，关闭预览时释放统计状态。
