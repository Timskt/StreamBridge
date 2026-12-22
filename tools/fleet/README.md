# 多节点巡检

在运维机上运行 `fleet`，一次采集多个流桥节点的状态，按清单顺序输出结果后退出。适用于定时任务和人工排障。网关可运行标准版、Lite Web 版，或使用诊断文件的 Lite 版。

## 快速开始

在仓库根目录构建独立工具。Go 版本要求见 [go.mod](../../go.mod)。

```sh
go build -o bin/fleet ./tools/fleet
cp tools/fleet/nodes.example.yaml tools/fleet/nodes.local.yaml
```

按现场情况编辑 [清单示例](nodes.example.yaml) 的本地副本。`name` 是巡检报告中唯一显示的节点标识，支持 1 至 64 个字母、汉字、数字、下划线或连字符。每个节点任选一种采集方式，文件路径相对于清单所在目录。

- 已有诊断文件。将网关 `run --diagnostics-file` 生成的文件定期同步到运维机，配置 `diagnostics_file` 即可。该路径也适合只读运维账号。网关约每 10 秒更新一次，巡检读取最后一个样本及最近点播记录。
- 本机工作台。为网关开启 `run --web --web-code-file /受限目录/session.web-code`，将 `port` 设为工作台端口，`code_file` 指向对应文件。Unix 文件权限需为 `0600` 或更严格，Windows 通过目录 ACL 限制访问。
- 已有 SSH 隧道。若本机 `127.0.0.1:18080` 转发至目标网关的 `127.0.0.1:8080`，填写 `port: 18080`、`web_port: 8080`。端口相同时可省略 `web_port`。通过 `code_env` 引用运维机上持有目标网关临时编辑码的环境变量名，也可用 `code_file` 指向受限的本地临时文件。工作台重启后编辑码会更新。

在线采集仅向本机 IPv4 回环发送一次 `GET /api/status`，使用工作台的 Bearer 编辑码及实际监听端口构造 Host 和 Origin，禁用 HTTP 代理和重定向。编辑码本身有配置权限，清单应由管理员维护，并确认转发的目标属于对应节点。巡检进程仅执行读取。清单、编辑码、诊断文件和 HTTP 正文大小上限分别为 1 MiB、160 字节、32 MiB 和 4 MiB，文件均需为常规文件。

```sh
./bin/fleet -config tools/fleet/nodes.local.yaml
./bin/fleet -config tools/fleet/nodes.local.yaml -json -parallel 2 -timeout 5s -max-age 45s
```

默认并发 4 个节点，支持 1 到 32。单节点 HTTP 超时默认为 3 秒。诊断文件最新样本与运维机的时差默认须在 30 秒内，调整 `-max-age` 时应覆盖导出及同步间隔。过期文件仍会显示上次观测值，状态为 `stale`。资源受限时可设 `-parallel 1`。

## 结果与故障定位

退出码 `0` 表示全部健康，`1` 表示至少一个节点异常或无法采集，`2` 表示参数、清单或输出有误。JSON 的 `total` 和 `healthy` 为节点总数与健康数，`nodes` 内每项包含别名、模式、健康标记及可用的 `issues` 和 `metrics`。采集失败时省略该节点的指标，其余节点仍会完成采集。

健康判定复用网关规则。进程应在运行，当前无告警，输入处于拉流或按需空闲状态，GB 目标已注册或处于计划外。注册统计的分母排除计划外目标。`sessions` 统计 ACK 已确认的活跃会话，`pending_acks` 统计待确认会话。首帧等待和停帧为当前会话的最大值。累计丢包、队列溢出、拒接和媒体错误等计数用于定位历史问题，重启或热替换时可能归零。

近期点播统计取网关保留的最近一组 INVITE，包含尚在进行的呼叫及拒接记录。首帧和第二帧计数表示网关成功写出视频，浏览器持续解码需在接收端核验。RSS、Go 堆、goroutine、文件描述符或句柄数由在线工作台按系统能力提供。报告仅包含节点别名、数值和固定故障码。

| 故障码 | 排查入口 |
| --- | --- |
| `unreachable`、`wrong_origin`、`http_status` | 工作台是否随网关运行、转发是否有效、本地和远端端口是否填反 |
| `code_file`、`invalid_code`、`unauthorized` | 编辑码文件权限、环境变量、网关重启后的新编辑码 |
| `invalid_status`、`invalid_diagnostics`、`stale` | 导出格式、文件完整性、同步周期与两端时钟 |
| `not_running`、`input_not_ready`、`input_retry`、`input_stalled`、`keyframe_wait` | 网关运行模式、上游连通性和关键帧间隔 |
| `registration_pending`、`registration_retry` | GB 注册状态和续期记录 |
| `packet_loss`、`queue_overflow`、`first_frame_wait`、`output_stalled` | 输入丢包、目标发送速度、首个关键帧与后续视频间隔 |
| `gateway_alert` | 查看该节点本地诊断中的其他告警 |

[部署与运维](../../docs/operations.md)
