# 服务升级与自动回滚

`streambridge update` 默认下载并替换程序，服务由运维人员重启。加上 `--auto-rollback` 后，升级命令会停止指定的服务、安装并启动新程序，依据本机诊断文件检查服务、GB 注册和输入视频。验收超时或服务启动失败时，命令自动换回旧程序并再次验收。重启会中断现有点播，宜安排在维护窗口。

Standard、Lite-Web 和 Lite 均支持本机 Linux systemd 系统服务及 Windows 服务控制管理器（SCM）。macOS launchd、Windows 任务计划程序和手工启动的进程使用[手工升级与回退](#手工升级与回退)。

## 验证明细与构建来源

正式 v 标签的发布任务先核对 18 个归档文件名及 SHA256SUMS，再用 GitHub Actions 构建来源证明签署清单与安装包。需要仓库允许 OIDC 和 attestations 写入。证明生成失败会阻止该次发布。普通 push、PR 和本地打包只提供校验和与包内 SBOM。

带预发布后缀的标签（例如 `v0.9.37-dev`）在 GitHub Releases 中标为预发布。要升级到该版本，需显式指定 `--tag v0.9.37-dev`；默认在线升级仍选择最新正式发行版。

下载正式版本后，可用较新的 GitHub CLI 验证安装包来自本仓库、指定工作流和预期标签。下例在 Bash 中执行，先将 tag 设置为下载版本的实际标签。

```bash
read -r -p '版本标签（含 v） ' tag
for file in SHA256SUMS streambridge-windows-amd64.zip; do
  gh attestation verify "$file" --repo Timskt/StreamBridge --signer-workflow Timskt/StreamBridge/.github/workflows/ci.yml --source-ref "refs/tags/$tag" || exit 1
done
sha256sum --check --ignore-missing SHA256SUMS
```

其他平台请换为对应包名。检查命令成功后再解压使用。旧版本可能缺少来源证明。内置 update 默认按 GitHub 发行清单校验 SHA256。可运行 `streambridge update --require-provenance --config configs/gateway.local.yaml` 强制验证安装包来源。此选项也适用于 --auto-rollback。需在执行升级的账户下预装支持 attestation verify 的 GitHub CLI，并确保可访问 GitHub 证明服务。程序按实际解析出的标签、仓库和工作流验证安装包，拒绝自托管构建器。验证限时一分钟，缺少工具、旧版本无证明、超时或验证失败均终止升级，保留运行程序与回退副本。该检查只在升级时启动一次 CLI，日常直播没有额外进程。

## 准备

1. 使用能写入程序所在目录、读取诊断文件、查看和启停对应服务的账号。在受管服务外另开终端，直接运行服务正在使用的 `streambridge`。服务应直接执行 `streambridge run`，使用程序和诊断 JSON 的绝对路径。
2. 让当前服务使用 `run --diagnostics-file`，每个实例独占一份文件。服务账号需要该目录的写权限。先让旧程序稳定运行，到文件包含连续健康样本后再升级。默认设置下通常至少等待一次约 10 秒的文件刷新。诊断文件路径和健康阈值详见[部署与运维](operations.md#诊断文件与监控接口)。
3. 升级期间保持服务启动参数和配置稳定。需要额外验证 YAML 时加 `--config`，候选程序会用升级命令所在终端的环境执行 `validate`。服务管理器单独设置的环境变量只在其启动的进程中可用。

### 离线安装包与试运行

从可信渠道取得对应系统、架构和版型的安装包及 `SHA256SUMS`，保留原始包名并传至设备本地磁盘。升级命令将原包复制到程序所在文件系统，核对 SHA-256 后才解包并运行候选版本检查。默认读取同目录的 `SHA256SUMS`，也可显式给 `--checksums`。本地校验和能检测传输损坏，校验文件的来源由交付流程确认。

~~~sh
./streambridge update --package /mnt/updates/streambridge-linux-amd64.tar.gz \
  --tag v0.9.36-dev --config /etc/streambridge/gateway.yaml --dry-run
~~~

试运行完成后程序及回退副本保持原样。要安装，按下方受管服务流程加入 `--auto-rollback`，或先停止手工运行的实例，再移除 `--dry-run` 执行。Windows 使用当前安装的 `streambridge.exe` 和对应 ZIP，Lite 或 Lite-Web 使用各自的归档。指定 `--tag` 时会检查候选版本。要求构建来源证明时须提供明确标签，且 GitHub CLI 仍需访问证明服务。

### Linux systemd

使用仓库的 systemd 模板时，可以用 `sudo systemctl edit streambridge.service` 设置以下覆盖项。沿用已有的 `--watch` 等运行参数时，将它们一并写入新的 `ExecStart`。

```ini
[Service]
ExecStart=
ExecStart=/usr/local/bin/streambridge run --config /etc/streambridge/gateway.yaml --diagnostics-file /var/lib/streambridge/gateway.diagnostics.json
```

执行 `sudo systemctl restart streambridge.service` 让旧程序开始生成诊断文件。确认旧服务正常后执行升级。

```sh
sudo /usr/local/bin/streambridge update --auto-rollback \
  --service streambridge.service \
  --diagnostics-file /var/lib/streambridge/gateway.diagnostics.json \
  --health-window 5s --health-timeout 90s
```

### Windows 服务

使用仓库的 `deploy/windows/install.ps1` 新建服务时，通过 `-DiagnosticsPath` 指定诊断文件。已有服务应在其启动参数中配置 `--diagnostics-file`。在具备服务操作权限的 PowerShell 中执行，`--service` 填写服务名称，路径按实际安装位置修改。

SCM 服务配置中的二进制路径和进程查询返回路径可能使用不同的大小写、斜杠形式或 Windows 扩展设备路径前缀。自动回滚检查会先规范化 Windows 路径并做不区分大小写比较，再核对目标文件。`TestWindowsSamePathAcceptsNativeAndSlashServicePaths` 供 Windows CI 验证实际文件路径解析，本机 Linux 还做了 native/slash/device-prefix 纯函数测试与 Windows amd64 交叉编译。当前现场部署失败的 PowerShell 命令尚未留存，不能将该修复认定为已验证了现场失败根因。

```powershell
& 'C:\StreamBridge\streambridge.exe' update --auto-rollback `
  --service StreamBridge `
  --diagnostics-file 'C:\ProgramData\StreamBridge\gateway.diagnostics.json' `
  --health-window 5s --health-timeout 90s
```

## 验收条件

| 参数 | 默认值 | 含义 |
|---|---|---|
| `--tag` | `latest` | 按当前系统、处理器和版本类型下载正式发行包，也可明确指定 `v` 开头的标签。 |
| `--health-window` | `5s` | 连续健康样本至少覆盖的时间，可选 3–60 秒。低帧率时应覆盖正常帧间隔。 |
| `--health-timeout` | `90s` | 从启动服务算起的验收时限，至少比窗口长 15 秒，最多 15 分钟。恢复旧程序时重新计时。 |
| `--require-video` | 关闭 | 启用后，升级前及每次启动验收都要求至少一路活动输入有视频帧增长。适用于持续拉流的部署。 |

- 升级前检查当前服务、程序路径和诊断文件。下载后核对发行包的 SHA-256 和程序版本，切换前再次检查旧服务健康。内容相同的重复升级保留正在运行的服务和原有备份。
- 从新进程启动后生成的 `samples` 取连续记录，末次采样距当前最多 15 秒，采样间隔最多 2.5 秒，窗口内运行时间应持续递增或持平。服务健康要求 `running` 为真、没有告警、每个 GB 目标为 `registered` 或 `scheduled`，输入为 `streaming` 或 `idle`。验收还会核对输入数量和每路目标数量。
- 每个 `streaming` 输入都需要在窗口内看到 `video_frames` 继续增长。按需输入可以保持 `idle`。全部按需的系统使用 `--require-video` 时，要确保重启后有客户端重新发起点播。升级命令仅观察本机计数，平台转码和终端画面仍需实际播放核对。
- 候选程序验收失败时，命令先核对当前及备份程序仍是本次切换的两份文件，再停止候选程序、交换文件并重启旧版。自动恢复只尝试一次。诊断过期、损坏、超出 32 MiB 或高密度部署的保留窗口太短时，可能无法通过验收。时间窗口需兼顾采样容量和低帧率。

## 结果与处理

- 返回码 0 表示受管服务通过验收。命令报告 `restored previous executable and verified service health` 时，升级失败且旧程序已恢复并通过验收，返回码为非零。此时 `.previous` 存放刚才失败的候选程序，再执行 `rollback` 会换回该候选程序。
- 若报告 `automatic rollback needs attention`，核对具体失败阶段、服务管理器状态、程序和 `.previous` 的版本。旧程序已恢复而服务仍无法启动时，先查看服务日志、启动限制、配置及上游连通性。若文件已被其他操作改动，请核对备份后手工处理。
- 从下载到回退验收，程序同目录的 `.update` 工作目录用于排他。命令收到正常中断信号后会尽量恢复已经停止的服务。断电或强制结束进程后，先检查程序、`.previous` 和 `.update/running` 三处文件，保留可恢复的完整程序，确认没有进行中的升级后再处理遗留目录。

## 手工升级与回退

按当前部署方式停止服务，执行 `./streambridge update`，需要指定版本时追加 `--tag`。重新启动并核验注册、输入视频和实际点播。若需恢复，停止服务后运行 `./streambridge rollback` 并重启。Windows 使用 `.\streambridge.exe`。升级与回退交换程序文件，配置文件和服务定义由运维人员单独管理。[正式版升级与回滚](operations.md#正式版升级与回滚)
