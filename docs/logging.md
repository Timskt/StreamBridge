# 限额环形事件日志

`run` 默认将运行日志写到标准错误。需要在设备上留存网关事件时，用 `--log-file` 指定已建目录下的绝对文件路径。标准版、Lite Web 和 Lite 均支持。

```sh
./streambridge run --config configs/gateway.local.yaml --log-file /var/log/streambridge/events.log
```

```powershell
.\streambridge.exe run --config .\configs\gateway.local.yaml --log-file 'D:\StreamBridge\logs\events.log' --log-max-mib 2 --log-files 2
```

| 参数 | 默认值 | 作用 |
| --- | --- | --- |
| `--log-file` | 关闭 | 开启本地事件文件，同时保留标准错误输出 |
| `--log-max-mib` | 4 | 每份文件含文件头的上限，1 到 1024 MiB |
| `--log-files` | 3 | 包含当前文件在内的总份数，1 到 16 |

默认上限为 12 MiB。以 `events.log` 为例，启动时打开 `events.log`、`events.log.1` 和 `events.log.2`，每份文件占用一个文件描述符或句柄。即将超过单份上限时，网关切换到下一份，循环覆盖最早的事件。文件头 `# streambridge-events-v1` 后的数字表示轮次，轮次最大的一份最新。首次启动从主文件开始，各文件初始轮次都为零。程序重启后接着写入最新的一份。所有槽位由网关独占写入，外部采集器可只读跟踪所有文件，并在长度缩小时从头读取。

配置文件的 `log_level` 同时控制标准错误和文件的日志级别，支持热更新。`info` 可查看注册、INVITE、ACK、媒体连接和重连，`warn` 适合减少低配设备写盘。启用工作台或 `--diagnostics-file` 后，采样告警会带上 `first_frame_wait`、`output_stalled` 等原因。文件只记录固定事件及有限字段，例如源和目标别名、重试次数、状态码。原始协议报文、错误正文、地址、认证数据、编辑码和呼叫标识均从事件文件中排除。排查时间线可结合 [运行诊断](operations.md) 使用。

## 目录与排障

- 为网关服务账号准备专用可写目录。Unix 文件创建权限为 `0600`。采用 `ProtectSystem=strict` 的 systemd 服务可在 `[Service]` 设置 `LogsDirectory=streambridge`，并在原 `ExecStart` 后追加上面的日志参数。Windows 应限制目录 ACL，仅允许运行账号和管理员访问。
- 路径包含所有轮转文件，需与 YAML、编辑码、诊断文件、程序和回滚副本分开。使用新文件名，已有文件需带流桥事件文件头且大小符合上限。符号链接、多个硬链接、无关文件或正在使用的槽位会导致启动失败。
- 路径和容量参数在启动时生效。调小容量前先停服务并归档旧文件，减少份数后按需清理原先多出的文件。更换文件名前缀也可以单独保留历史记录。
- 运行期间遇到写盘失败时，进程向标准错误报告一次并继续转发媒体。检查空间与目录权限后重启网关以恢复文件记录。限额只覆盖上述事件文件，服务管理器收集的标准错误、诊断 JSON 和录像分别管理。
