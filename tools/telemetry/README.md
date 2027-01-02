# 外置数据采集、消息和模型适配器

这些进程可独立启停。`collect.py` 可从 Modbus TCP/RTU、串口 JSON、Linux SocketCAN 和 OPC UA 读取数值，写入一个 JSON 素材或将样本交给 Standard 工作流。`relay.py` 桥接 RabbitMQ 或 WebSocket，`notify.py` 将工作流通知发送到 RabbitMQ，`detect.py` 调用受控模型处理抽样画面。网关和 Lite 无需安装 Python 依赖。使用 JSON 素材时，每个文件只分配给一个采集进程，Standard 通过 `text` 图层的 `data.field` 读取。

## 安装

在仓库根目录准备 Python 3.10 或更高版本。下例使用独立虚拟环境和已存在的绝对路径素材目录。采集进程需要目录写权限，建议与 StreamBridge 使用同一服务账号。两个进程的 `STREAMBRIDGE_ASSETS` 均指向这一目录。

```sh
python3 -m venv .venv-telemetry
.venv-telemetry/bin/python -m pip install -r tools/telemetry/requirements.txt
export STREAMBRIDGE_ASSETS=/var/lib/streambridge/assets
```

## 选择采集点

以下地址用于本机模拟。将其中一段 JSON 保存到素材目录外的独立配置文件，按设备手册填写实际授权端点和点位。采集操作均为只读。Modbus TCP 为明文，OPC UA 默认为匿名 NoSecurity 会话，均应在相应的隔离网络中使用。

### Modbus TCP

将下面的内容保存为 `modbus.json`。`unit` 为 1–247。`address` 为协议中从零开始的寄存器偏移，手册若以 40001 表示首个保持寄存器，此处填写 0。`holding` 用功能码 03，`input` 用功能码 04。每个点仅请求其类型占用的 1、2 或 4 个连续寄存器。

```json
{
  "endpoint": "modbus://127.0.0.1:1502",
  "unit": 7,
  "file": "meter.json",
  "interval": 1,
  "timeout": 5,
  "points": {
    "sensor.t": {"table": "holding", "address": 0, "type": "i16", "scale": 0.1, "decimals": 1},
    "sensor.pressure": {"table": "input", "address": 8, "type": "f32", "word_order": "little", "decimals": 2}
  }
}
```

整数类型为 `u16`、`i16`、`u32`、`i32`、`u64`、`i64`，浮点数为 `f32`、`f64`。每个 16 位寄存器内部按高字节在前解析。多寄存器数值默认高字在前，`word_order: little` 表示低字在前。

### OPC UA

将下面的内容保存为 `opcua.json`。只读显式配置节点的 Value 属性，支持数字型和字符串型 NodeId。服务器需返回质量为 Good 的有限数值标量。

```json
{
  "endpoint": "opc.tcp://127.0.0.1:4840/demo/",
  "file": "line.json",
  "points": {
    "line.speed": {"node": "ns=2;s=Line.Speed", "decimals": 1},
    "line.count": {"node": "ns=2;i=9"}
  }
}
```

每个配置支持 1–32 个点。点名使用 1–8 层点分路径，最多 128 个 UTF-8 字节。两种协议都可按 `原值 × scale + offset` 换算，默认乘 1 加 0，`decimals` 可选 0–12 位小数。`interval` 为完成一轮后的等待秒数，范围 0.25–3600，默认 1。`timeout` 为整轮读取超时秒数，范围 0.25–60，默认 5。配置文件上限为 64 KiB。

配置 `"secure": true` 后使用 Basic256Sha256 签名并加密。将 `STREAMBRIDGE_OPCUA_CERTS` 指向独立私有证书目录的绝对路径，放入客户端证书 `client.der`、客户端私钥 `client.pem` 及已核对的服务端证书 `server.der`。将 `STREAMBRIDGE_OPCUA_URI` 设为客户端证书登记的 Application URI。POSIX 上私钥须仅所有者可读写。使用账号时，成对通过服务环境注入 `STREAMBRIDGE_OPCUA_USER` 与 `STREAMBRIDGE_OPCUA_PASSWORD`。诊断日志只显示固定原因。

## 启动和叠加

先用 `--once` 采集一轮并保留结果。去掉它可持续轮询并复用连接。运行第二个端点时，在另一进程中使用 `opcua.json`。

```sh
.venv-telemetry/bin/python tools/telemetry/collect.py modbus.json --once
.venv-telemetry/bin/python tools/telemetry/collect.py modbus.json
```

在 StreamBridge 配置中将以下图层加入目标使用的滤镜模板。相同的 `sensor.t` 可以用阈值切换文字颜色，`min` 包含下界，`max` 排除上界。中文显示需要支持中文的字体。

```yaml
layers:
  - type: text
    file: meter.json
    data: {field: sensor.t, prefix: "温度 ", suffix: " ℃", max: 30}
  - type: text
    file: meter.json
    color: "#ff3030"
    data: {field: sensor.t, prefix: "温度 ", suffix: " ℃", min: 30}
  - type: text
    y: 40
    file: line.json
    data: {field: line.speed, prefix: "线速 ", suffix: " m/min"}
```

采集器只接受素材目录内的普通 `.json` 文件名，使用同目录临时文件和原子替换，POSIX 新文件权限为 0600。数值未变化时跳过写盘。任一点异常、超时或快照超过 1024 字节时，整份快照更新为 `{}`，隐藏过期数值。后续轮询重连，成功后自动恢复。持续运行时正常停止会清空快照。突然断电、进程强杀或失去写权限可能保留上次结果，素材读取端没有独立过期计时器。单次模式退出码 0 表示成功，1 表示采集失败，2 表示配置、依赖或文件操作异常。

## 本机验证

下面的测试使用两个仅在 `127.0.0.1` 随机端口监听的模拟服务，经真实协议和命令行子进程完成采集。设置 `TELEMETRY_TEST_GO=1` 时，测试还会通过仓库内的 Go 解析器核验结果，需要项目指定的 Go 工具链。省略该变量可单独验证 Python 部分。

```sh
TELEMETRY_TEST_GO=1 .venv-telemetry/bin/python tools/telemetry/test_collect.py -v
```

本机用 Python 3.10、pymodbus 3.11.4、asyncua 2.1.0 核验指定寄存器读请求、正负数与字序、OPC UA 节点和质量及证书会话、64 位整数、异常清空、持续轮询恢复和正常停止。启用 Go 验证后另核对阈值渲染。现场设备互通与板端资源占用仍待实测。

## RabbitMQ 工作流输入和变量发布

每个 `relay.py` 进程连接一个已创建的队列，并执行一个固定方向。输入端将消息交给 Standard 工作台中的已保存工作流。发布端按配置读取一个 `web` 变量，把新版本送入另一个队列。输入和发布使用不同的队列和连接 ID。

以下本机配置保存为 `rabbit-input.json`。在工作台保存并启用 `sensor` 工作流，添加 `set_variable` 动作，固定参数为 `{"namespace":"web","key":"temperature","type":"number","ttl_seconds":60}`，值路径为 `/value`。输入消息的 `value` 可为 JSON 对象，例如 `{"value":27.5}`。

```json
{
  "id": "temperature-input",
  "direction": "input",
  "endpoint": "amqp://127.0.0.1:5672/workshop",
  "queue": "temperature-events",
  "gateway": "http://127.0.0.1:18080",
  "graph": "sensor",
  "max_age": 60,
  "interval": 0.25
}
```

为输入端创建独立 `integration` 账号，授予 `workflows: ["sensor"]` 及 `write: ["web:temperature"]`。发布端使用另一个账号，配置只需 `read: ["web:temperature"]`。将对应账号的 Bearer 登录码分别通过 `STREAMBRIDGE_ADAPTER_CODE` 注入各进程。RabbitMQ 用户名、密码分别通过 `STREAMBRIDGE_RABBIT_USER` 和 `STREAMBRIDGE_RABBIT_PASSWORD` 注入。为输入端和发布端的 RabbitMQ 账号分别配置队列消费和出站发布所需的权限。远程 broker 使用系统 CA 校验的 `amqps://`，并把完整地址加入 `STREAMBRIDGE_ADAPTER_ENDPOINT`。原有 `direction: input` 加 `variable` 和 `ttl_seconds` 的配置走编辑账号兼容模式。服务账号使用上例的固定工作流。[网关服务账号](../../docs/operations.md#自动化服务账号)

以下本机配置保存为 `rabbit-output.json`。`interval` 默认 1 秒，范围为 0.25–3600 秒。输入端用它控制成功消费之间的最小等待，发布端用它控制读取变量的间隔。

```json
{
  "id": "temperature-output",
  "direction": "output",
  "endpoint": "amqp://127.0.0.1:5672/workshop",
  "queue": "temperature-values",
  "gateway": "http://127.0.0.1:18080",
  "variable": "temperature",
  "interval": 1
}
```

在分别注入凭据的服务环境中启动两条命令。加 `--once` 可验证一次消费或发布。

```sh
.venv-telemetry/bin/python tools/telemetry/relay.py rabbit-input.json
.venv-telemetry/bin/python tools/telemetry/relay.py rabbit-output.json
```

输入只接受包含 `id`、`sampled_at_ms`、`value` 的 JSON 对象，最大 16 KiB。`id` 由发布方生成，`sampled_at_ms` 是采样时的 UTC Unix 毫秒。重投保留原 ID、载荷和采样时间。`max_age` 为 1–600 秒，默认 60 秒。RabbitMQ 预取为一。适配器在网关返回已验证的 200、202 或同事件的 `succeeded`、`pending` 回执后才手动 ACK。WebSocket 使用相同判定，成功时返回 `accepted`、`pending` 或 `duplicate`，拒收时返回 `rejected`。受理防抖事件之后可到网关执行历史核对最终结果。

网关按连接 ID 与消息 ID 的组合去重，默认在内存保留十分钟。Standard `run --web` 可对低频工作流图启用 `persist_delivery_receipts: true`，在同一配置路径重启后继续使用原十分钟窗口，所有图共享 256 条持久回执。执行中、429、5xx、暂时网络错误或无法验证的网关应答最多用同一事件 ID 尝试三次，等待间隔为 1 秒和 2 秒，过期时提前结束。首次动作失败、取消、被较新事件取代、身份或载荷冲突、权限错误、无效消息、已过期和重试耗尽均拒收。重投返回 `uncertain` 表示网关保留了受理标记且无法确认结果，立即拒收并交由运维核对。RabbitMQ 使用 `Basic.Reject(requeue=False)`，由队列配置决定死信去向。超出 Pika 消息体上限的消息会使 AMQP 连接关闭。请在 broker 和生产方限制消息大小，并为队列配置投递次数上限与死信策略。[跨重启入站去重](../../docs/workflows.md#跨重启入站去重)

升级时先更新网关，再更新适配器。旧网关返回的普通 409 duplicate 没有可验证状态，新适配器重试后报告 `receipt_unconfirmed`。排查拒收可在工作台「工作流 → 执行记录」核对相应时间和图，日志仅输出固定原因。避免改用新事件 ID 重发状态不明的消息。[HTTP 事件状态回执](../../docs/workflows.md#http-事件入口)

变量经默认交换机发布，使用 `mandatory` 和 publisher confirm，消息为持久属性的 JSON。每条消息携带稳定的 AMQP `message_id`、同值的 JSON `id`、采样 UTC 毫秒和变量值。NACK、协议断开或确认未到时会重连并重试当前仍有效的版本，重试保持消息 ID，过期时间根据变量剩余 TTL 重新计算。确认后该进程跳过同一版本。进程重启或确认丢失时可能再次发出，接收端可按 ID 去重。变更较快时以当前变量值为准。工作流主动发出的签名通知可交给下节的 `notify.py`。

Python 3.10 起支持网关的 RFC3339Nano 变量到期时间与通知时间。毫秒 TTL 计算保留到毫秒，低于一毫秒的小数位截去。

每进程维护一个 AMQP 通道，最多处理一条未确认消息，HTTP 连接上限为二。结果日志使用固定状态和原因，重复状态压缩。核心 Go 网关与 Lite 无新增进程或依赖。下列测试覆盖独立 Standard 网关、最小授权、200 与 202 确认、断线重投去重、越权拒收、出站 NACK 重试、TTL 和连接回收。AMQP 端为本机协议假端，真实 broker、TLS 证书链与现场部署仍需验证。

```sh
go build -o /tmp/streambridge ./cmd/gateway
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python tools/telemetry/test_adapters.py \
  Adapters.test_live_rabbitmq_restricted_input_output_and_reconnect \
  Adapters.test_amqp_duplicate_receipts_and_retry_budget \
  Adapters.test_live_redelivery_after_lost_workflow_reply -v
```

## WebSocket 工作流输入与变量发布

`relay.py` 使用同一份消息与投递回执格式。将 RabbitMQ 示例的 `endpoint` 改为本机 `ws://127.0.0.1:19092/events`，删除 `queue`，用 `STREAMBRIDGE_BROKER_TOKEN` 注入对端的 Bearer 认证。握手带 `X-Connection-Id`，其值取配置中的 `id`。远程连接使用系统 CA 校验的 `wss://`，并在 `STREAMBRIDGE_ADAPTER_ENDPOINT` 准确指定完整地址。网关服务账号仍沿用 RabbitMQ 的最小授权。

输入端由服务器逐条发送 JSON 文本消息，适配器返回 `{"id":"同一消息 ID","status":"accepted"}` 一类回执。发送端等待上一条回执后再发送下一条。输出端由适配器发送消息，等待服务器用同一个 ID 回复 `accepted`、`pending`、`duplicate` 或 `rejected`。如果远端拒绝、断开、回执格式不符或十秒内未确认，适配器退避，从当前仍有效的变量版本重试。用同一消息 ID 追踪重投。WebSocket 没有 AMQP 预取与死信配置，重投和过期由消息发送方按自身业务需要管理。

## 工作流通知发布到 RabbitMQ

`notify.py` 接收同一主机上 StreamBridge Standard 工作流的签名 Webhook，把通知原样发布到一个预先创建的 RabbitMQ 队列。工作流选择固定接收方，事件参数无法指定队列、交换机或 broker。配置文件示例 `rabbit-notify.json` 如下。

```json
{
  "id": "workshop-notify",
  "endpoint": "amqp://127.0.0.1:5672/workshop",
  "queue": "workshop-notifications",
  "receiver": "operations",
  "listen_port": 19091,
  "ttl_seconds": 300
}
```

适配器在 `127.0.0.1:<listen_port>/workflow` 监听。服务环境需注入 `STREAMBRIDGE_RABBIT_USER`、`STREAMBRIDGE_RABBIT_PASSWORD` 与单独生成的 `STREAMBRIDGE_WEBHOOK_SECRET`。远程 broker 只能用通过系统 CA 校验的 `amqps://` 地址，并以 `STREAMBRIDGE_ADAPTER_ENDPOINT` 精确许可整个地址。授权 RabbitMQ 账号访问指定虚拟主机及该发布所需权限。队列的创建、持久化、长度限制、死信与消费权限在 broker 配置。

```sh
.venv-telemetry/bin/python tools/telemetry/notify.py rabbit-notify.json
```

在网关服务环境单独注入同一个 `STREAMBRIDGE_WEBHOOK_SECRET`。网关 YAML 可使用一个独立接收方，配置后重启。工作台中也可通过「网络与日志 → Webhook 告警」设置相同接收方。

```yaml
webhooks:
  - id: operations
    endpoint: http://127.0.0.1:19091/workflow
    secret: ${STREAMBRIDGE_WEBHOOK_SECRET}
    workflow_events: true
    timeout_seconds: 9
    max_retries: 2
    queue_size: 16
```

工作流添加「发送 Webhook 通知」，接收方填 `operations`。运行状态中工作流回执、Webhook 结果和 AMQP `message_id` 使用同一个值。签名不符、接收方不匹配、过期或请求格式错误会收到确定的 4xx。网关也会将健康转换告警发给该接收方，这些 `streambridge.alert` 请求会得到 422，不进入业务通知队列。健康告警可另设接收方。外部触发账号仍需从网关获准访问对应的工作流和接收方。[工作流配置与权限](../../docs/workflows.md#工作流-webhook)

适配器使用默认交换机、持久消息、`mandatory` 和 publisher confirm。只有 broker 确认路由并接受消息才返回 HTTP 204。503、408 和过载时的 429 由网关现有策略重试，也可配合网关的补发文件。确认或 HTTP 应答丢失可能导致重复，消费者可按 AMQP `message_id` 幂等处理。204 表示 broker 接收，消费端的处理结果由消费者核对。

通知 TTL 为 1–86400 秒，默认 300 秒。从签名中的 UTC 时间与适配器接收时间两者的较早值起算。发送端时钟最多允许超前 5 秒，超出返回 422。建立连接和重试都消耗剩余时间，发布时的 AMQP 消息有效期最多为配置的 TTL。过期请求以 410 终止。

若工作流同时配置了 `schedule` 和 `interval_seconds`，接收端可用 `workflow.origin=calendar_interval` 识别日历时段内的周期触发。每次触发独立生成回执。调度日期、事件体及变量值不会加入通知。

每进程常驻一个回环监听，无发布队列。最多维护八条 HTTP 连接。每条最长十秒，含请求头的输入总量最多 20 KiB。每次只读取一份最多 16 KiB 的请求体并发送一个待确认消息，读请求体最多两秒，连接和确认合计最多五秒，故障关闭最多一秒。连接按需建立，空闲 30 秒释放。核心和 Lite 无新增常驻进程或依赖。下列命令使用本机 AMQP 假接收端，包含实际 Standard 网关签名投递与 NACK 后重试。

```sh
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python tools/telemetry/test_adapters.py -v
```

可单独复现日历内周期的连续通知、暂停与空闲回收。测试运行 Standard 网关和实际适配器，AMQP 回执由本机协议假接收端返回。

```sh
go build -o /tmp/streambridge ./cmd/gateway
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python tools/telemetry/test_adapters.py \
  Adapters.test_live_calendar_interval_notification_amqp -v
```

## 实时控制台检测

在标准版工作台开启对应滤镜的实时预览，再用 `detect.py` 从同一分支抽样。配置中的 `preview_tracking: true` 让控制台显示该分支的检测框。应用只给持续使用中的分支签发检测采样，独立适配器不会启动后台拉流。选定的模型服务接收处理后的 JPEG，其中已应用当前滤镜。模型地址须为回环地址，或经环境变量精确许可的 HTTPS 地址。

```json
{
  "gateway": "http://127.0.0.1:18080",
  "source": "camera-1",
  "sample_filter": "privacy",
  "filter": "privacy",
  "model": "http://127.0.0.1:19090/detect",
  "preview_tracking": true,
  "interval": 2,
  "timeout": 3,
  "ttl_seconds": 8
}
```

通过环境变量 `STREAMBRIDGE_ADAPTER_CODE` 和 `STREAMBRIDGE_MODEL_TOKEN` 注入凭据。模型响应带 `detections` 数组，框的 `x`、`y`、`width`、`height` 在 0–1，`score` 为 0–1，`label` 为非空文本，可选 `track_id` 必须在结果内唯一。适配器以实际 JPEG 宽高换算像素，筛选最多 8 框，不需要手填宽高。关闭 `preview_tracking` 可继续使用原烧录模式，按永久图层之后、最终缩放前的画幅填写 `width` 和 `height`。

```sh
.venv-telemetry/bin/python tools/telemetry/detect.py detect.json --once
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python tools/telemetry/test_adapters.py -v
```

本机端到端测试 `test_live_preview_tracking_masks_ttl_and_recovery` 使用回环合成 H.264、真实滤镜、假模型和像素解码。核对同一 ID 的框随模型更新、遮罩交叠框排除、返回图像随时间变化、在播改遮罩、同尺寸重连、令牌单用及退出回收。配套 Go 测试覆盖认证、读取权限和遮罩坐标投影。[控制台权限与限制](../../docs/live-console.md#检测框和跟踪)

## 本机查看适配器运行状态

四种进程均可用 `--status-id` 启用状态快照。默认关闭。为服务账号准备素材目录之外的专用私有目录。POSIX 目录归该账号所有，权限设为 `0700`。Windows 用目录 ACL 将访问权限定给服务账号和有权管理该服务的管理员，新建文件继承目录权限。状态目录使用本机支持独占文件锁的文件系统。

下面示例观察同一主机的两个适配器。进程启动时继承 `STREAMBRIDGE_TELEMETRY_STATUS`。状态别名为 1–48 位小写字母、数字、短横线或下划线，首位为字母。为每条配置指定唯一的公开别名。

```sh
install -d -m 0700 /var/lib/streambridge/adapter-status
export STREAMBRIDGE_TELEMETRY_STATUS=/var/lib/streambridge/adapter-status
.venv-telemetry/bin/python tools/telemetry/relay.py rabbit-input.json --status-id temperature-input
# 在另一个服务中启动发布端
.venv-telemetry/bin/python tools/telemetry/relay.py rabbit-output.json --status-id temperature-output
# 使用同一服务账号在本机查询
.venv-telemetry/bin/python tools/telemetry/adapter_status.py temperature-input temperature-output
```

一次查询最多读取 32 个不同别名，输出一个按别名索引的 JSON 对象。全部 `running` 时退出码为 0，有其他状态时为 1，调用参数无效时为 2。

要在工作台集中查看，在 **Standard 网关服务** 中设置上面的 `STREAMBRIDGE_TELEMETRY_STATUS` 和 `STREAMBRIDGE_TELEMETRY_ALIASES=temperature-input,temperature-output`。目录使用没有符号链接的本机绝对路径。重启 `run --web` 后，使用编辑账号展开「工作流 → 外置适配器」。按别名、协议或健康状态筛选，展开单行核对回执和最近错误。网关只读取明确列出的快照。访问范围与工作流编辑权限一致，整机只读码、监看账号和集成账号均无权读取。省略别名列表即关闭。[API、权限和资源限制](../../docs/workflows.md#工作台查看外置适配器)

| 字段 | 含义 |
| --- | --- |
| `health` | `starting` 表示正在启动或建立连接，`running` 表示状态写入新鲜且适配器处于工作或等待状态，`degraded` 表示退避或最近业务结果失败/拒绝。`stopped` 和 `failed` 表示进程正常结束或错误退出。超过 45 秒没有活动快照显示 `stale`，缺失、权限或格式错误显示 `unavailable` |
| `state`、`stage`、`retry_at_ms` | 当前步骤及预计重试 UTC 毫秒。`receive` 包含等待输入或下一次出站轮询，`gateway`、`publish` 和 `ack` 可以区分网关受理、发布与消费确认 |
| `counts`、`inflight`、`peak` | 自本进程启动以来的累计数、当前在途数及在途峰值。每进程在途上限为一。`received` 是进入处理的采样或消息，`retries` 是同一入站事件向网关追加请求，`reconnects` 是成功重建外部连接。HTTP 和无持久连接的采集方式以业务步骤观察，连接字段可以省略 |
| `disconnects`、`idle_closes` | `relay.py` 和 `notify.py` 在建立连接后报告实际观察到的 AMQP 或 WebSocket 异常断开次数。`notify.py` 主动释放空闲连接单独计入 `idle_closes`。尚未建立连接、旧快照或其他进程省略 `disconnects`，工作台显示「未上报」 |
| `accepted`、`pending`、`duplicate` | 已验证的网关受理回执。`pending` 仍需在工作流执行记录中核对最终结果。`ack_sent` 和 `reject_sent` 仅统计适配器成功向传输层提交消费确认或拒收，重投仍需按原事件 ID 去重 |
| `confirmed`、`negative_acks`、`unconfirmed` | 出站 broker 确认或 WebSocket 对端确认、明确拒绝或无法路由、确认丢失或未取得的在途结果。`confirmed` 只证明对端受理。发生重复投递时仍需按业务回执去重 |
| `last_success_ms`、`last_error_ms`、`last_error`、`last_error_stage`、`last_duration_ms` | 最近一次已知成功、最近错误 UTC 毫秒、固定错误枚举、阶段及最近在途操作时长。错误记录在后续成功后仍保留，比较两条时间可判断恢复 |

`running` 反映本机进程与最近已知状态，业务活跃度需结合最近成功时间及计数判断。`relay.py` 在轮询等待期间可感知 AMQP 断开并处理 WebSocket 的 ping/pong 和关闭，重连时沿用本进程已确认的变量版本。`notify.py` 空闲时按原预算释放 broker 连接，从下一次实际发布判断可用性。快照仅包含固定字段、枚举、时间和数值。升级时同步更新 `adapter_status.py`、桥接脚本和网关。新版可读旧快照，旧版严格校验器会拒绝含 `disconnects` 的快照。回退时先停对应写进程，将该别名的 JSON 快照移出状态目录后再启动旧版。

每个别名只允许一个写进程，重复启动会显示别名冲突。启用时写入一个上限为 2 KiB 的 JSON 快照和持有一个锁。更新通过同目录原子替换，活跃期间最多每五秒写一次，空闲每十五秒写心跳。启动和正常退出各立即写一次。运行中写入失败时限频重试，原有业务继续运行。退出时关闭锁和目录句柄，保留最近快照。强制结束后操作系统释放锁，旧快照超过新鲜度窗口后显示 `stale`。停用旧别名后可清理其状态与空锁文件。不要删除活跃进程的锁文件。

本机状态测试覆盖四种实际子进程、重复别名拒绝与释放、强制停止到过期、忙碌与取消、AMQP 重投与 NACK、WebSocket 空闲心跳与重连、限频写入和权限检查。Windows 原生文件锁、ACL、服务停止方式及真实 broker、工业端点或模型服务仍需在实际机器验证。

Linux amd64、Python 3.10 的回环 WebSocket 对照每秒采样一次。启用与关闭状态分别启动一个适配器，用相同限速连接本机模拟端。

| 场景 | 关闭状态 | 启用状态 |
| --- | --- | --- |
| 空闲 22 秒 | RSS 31288 KiB，7 个文件描述符 | RSS 31308–31312 KiB，9 个文件描述符，3 个快照版本 |
| 约 4 条/秒，32 秒 | 128 条全部确认，RSS 31484–31512 KiB，8 个文件描述符，累计进程 CPU 140 ms，确认间隔峰值 254.0 ms | 128 条全部确认，RSS 31612–31644 KiB，10 个文件描述符，累计进程 CPU 160 ms，确认间隔峰值 254.1 ms |

空闲 CPU 变化低于本次 10 ms 的采样精度。两次对照的适配器退出后连接均释放。另跑 3 组各 10 万次的受理和 ACK 计数循环，每次约 2.85–2.99 µs CPU，仅计字段更新。长期趋势、高并发、ARM 与 Windows 实际资源成本待验。

此前本机 Standard 适配器全套 39 项通过，含状态专项 12 项和真实网关进程联调 7 项。跟踪测试收到 61 个不同视频单元，最大输入间隔 100.6 ms。JPEG 模型回环的首次事件用时 1.11 秒，最大采样间隔 1.02 秒。服务端和工业设备使用本机模拟端。

2027-01-02，使用本机 Standard 进程重跑状态专项，13 项通过。`test_live_status_workbench_read_only` 将四类 Python 写入器快照与网关 API 逐字段比对，并验证集成账号拒绝。消息适配器通过 AMQP 与 WebSocket 本机假端核对断开和重连各一次。工作台截图与资源采样的复测范围见[工作流本机回归](../../docs/workflows.md#本机回归)。

```sh
.venv-telemetry/bin/python -m unittest discover -s tools/telemetry -p 'test_*.py' -k status -v
go build -o /tmp/streambridge ./cmd/gateway
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python -m unittest discover -s tools/telemetry -p 'test_*.py' -k status -v
STREAMBRIDGE_TEST_GATEWAY=/tmp/streambridge .venv-telemetry/bin/python -m unittest discover -s tools/telemetry -p 'test_*.py' -v
```
