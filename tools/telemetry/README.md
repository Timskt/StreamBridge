# Modbus TCP 和 OPC UA 数值叠加

本工具作为可选的独立进程运行，把一个端点的指定数值写入一个 JSON 素材。StreamBridge 标准版通过 `text` 图层的 `data.field` 读取。采集进程按需启动，Go 程序和 Lite 版无需安装 Python 依赖。每个输出文件只分配给一个采集进程。

## 安装

在仓库根目录准备 Python 3.10 或更高版本。下例使用独立虚拟环境和已存在的绝对路径素材目录。采集进程需要目录写权限，建议与 StreamBridge 使用同一服务账号。两个进程的 `STREAMBRIDGE_ASSETS` 均指向这一目录。

```sh
python3 -m venv .venv-telemetry
.venv-telemetry/bin/python -m pip install -r tools/telemetry/requirements.txt
export STREAMBRIDGE_ASSETS=/var/lib/streambridge/assets
```

## 选择采集点

以下地址用于本机模拟。将其中一段 JSON 保存到素材目录外的独立配置文件，按设备手册填写实际授权端点和点位。协议均为只读，Modbus TCP 为明文，OPC UA 使用匿名 NoSecurity 会话，适用于隔离网络中允许此模式的服务。需要证书或账号的 OPC UA 服务尚待适配。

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

已用 Python 3.10、pymodbus 3.11.4、asyncua 1.1.8 验证指定寄存器读请求、正负数与字序、OPC UA 节点和质量、64 位整数、Go 阈值渲染、异常清空、持续轮询恢复、正常停止以及写入失败时保留完整旧文件。现场设备互通、证书会话与板端资源占用仍待实测。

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
