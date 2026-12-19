# Operations

## Configure and validate

1. Copy `configs/gateway.example.yaml` to `configs/gateway.local.yaml`. On Linux and macOS restrict access with `chmod 600`. The example has two sources, each with two platform targets. Replace the documentation addresses and IDs with the assigned values.
2. Use a unique set of registration, device and channel IDs for each target on the same registrar (host and port). A single target may reuse the same value for all three. `registration_id` defaults to `device_id` and determines the SIP AOR and Contact. `username` identifies the Digest account, which may be shared if the platform allows it.
3. Set `sip.advertised_ip` to an IPv4 address reachable by the platforms. Wildcard listeners require an explicit advertised address. Allow UDP to the SIP listener. Set `sip.rtp_listen_ip` to the desired media interface. Allow outbound UDP from the RTP port range and outbound TCP to the receiver port negotiated in SDP. For separate media servers, list their individual IPv4 addresses in the target's `media_ips`. The SIP source filter uses only `server`.
4. Set `CAMERA_RTSP_URL` and `CAMERA2_RTSP_URL` to the complete source URLs. Set `GB28181_USERNAME`, `GB28181_PASSWORD`, `GB28181_B_USERNAME` and `GB28181_B_PASSWORD` for the two platforms. Use separate variable names for each target if assigned individual credentials. The loader expands each `${NAME}` once and preserves literal dollar signs in the supplied values.
5. To enable control, configure the source's `onvif` endpoint and set `CAMERA_ONVIF_USERNAME` and `CAMERA_ONVIF_PASSWORD` for a confirmed, independent ONVIF account with PTZ permission. Leave the block commented out until control is authorized.

Run the following commands from the project root after building the binary. `validate` checks local configuration only. `run` connects to the configured RTSP sources and registrars.

```sh
./bin/streambridge validate --config configs/gateway.local.yaml
./bin/streambridge run --config configs/gateway.local.yaml
```

## SIP and media lifecycle

The gateway sends REGISTER and Keepalive on the bound SIP socket. If the INVITE Request-URI uses the IP and port reported by that registrar in the successful REGISTER response's Via `received` and `rport`, the gateway advertises that binding in the dialog Contact for ACK and BYE. On shutdown each registration worker attempts a bounded REGISTER with Expires 0 for its active binding. A failed deregistration is logged and the binding expires according to the granted lifetime.

For TCP media the platform listens and offers `a=setup:passive` or `actpass`. The gateway answers with `a=setup:active`, `a=connection:new` and SDP port 9. After a matching ACK the gateway dials the offered port from a system-assigned local port. A matching BYE or TCP peer closure releases the output. A new INVITE can start another output while the source keeps its single RTSP connection.

## Capacity reference

A single StreamBridge process on Ubuntu 22.04 (Intel Core i7-10700K, amd64, CGO disabled) pulled one H.264 1920×1080, 25 fps camera stream with G.711 A-law audio over RTSP/TCP. Two registered device IDs on one SIP registrar received independent active TCP media sessions. Process CPU is measured relative to one logical CPU. Bandwidth comes from Linux TCP socket counters. Playback and decoding ran in separate processes.

| Active outputs | One-second samples | Average CPU | Average RSS | Peak sampled RSS | Input | Combined output |
|---|---:|---:|---:|---:|---:|---:|
| 0 | 19 | 1.05% | 15.08 MiB | 15.57 MiB | 5.95 Mbit/s | 0 |
| 2 | 50 | 1.65% | 15.08 MiB | 15.52 MiB | 6.11 Mbit/s | 12.22 Mbit/s |

Memory and CPU vary with codec, bitrate, queue occupancy, network conditions and processor. Measure on the target board with its camera profile and expected number of concurrent outputs. Each output carries the full encoded stream. Use `uname -m` to select a Linux build (`x86_64`, `aarch64` or `armv7l`).

## Linux / systemd

- Create the unprivileged `streambridge` user and group and the `/etc/streambridge` directory. Install the binary at `/usr/local/bin/streambridge` and make `/etc/streambridge/gateway.yaml` readable by the service account.
- Store environment variables in `/etc/streambridge/secrets.env` with root ownership and mode `0600`. The system service manager reads this file.
- Copy `deploy/systemd/streambridge.service` to `/etc/systemd/system/`. Run `systemctl daemon-reload` followed by `systemctl enable --now streambridge.service`.
- Inspect `systemctl status streambridge.service` and `journalctl -u streambridge.service`.

## Windows service

Run `deploy/windows/install.ps1 -GatewayPath <path-to-exe> -ConfigPath <path-to-yaml>` from an elevated PowerShell session. The script registers an automatic service named `StreamBridge` by default. The executable handles Service Control Manager start, stop and shutdown events and also runs in a console. Supply environment variables to the service process or use a protected local config readable by the service account. Reboot after changing machine-level environment variables so the service manager picks them up. Start with `Start-Service StreamBridge`.

## macOS launchd

Copy `deploy/macos/com.example.streambridge.plist` to a protected local file and replace all placeholders. The default binary path is `/usr/local/bin/streambridge` and the config path is `/usr/local/etc/streambridge/gateway.yaml`. Choose a service account with access to the config and log paths. Restrict access to any plist containing environment values. Use `launchctl bootstrap` in the intended launchd domain.

## PTZ behavior and safety

- The platform sends `DeviceControl` as SIP MESSAGE. StreamBridge accepts only validated GB28181 PTZCmd pan/tilt/zoom/stop bits and forwards an ONVIF ContinuousMove or Stop to the source's configured camera.
- Movement commands are bounded by the configured speed scale, per-request timeout, and move watchdog. A stop command cancels the watchdog and calls ONVIF Stop.
- The SIP 200 response acknowledges receipt; a MANSCDP DeviceControl Response MESSAGE reports the camera command result. A SOAP fault or unavailable PTZ profile is reported as control failure.
- Presets, recording, alarms, arming, focus and iris return UNSUPPORTED_CONTROL.
- Before enabling physical control, confirm camera PTZ is safe to move, ONVIF is enabled, the service account has the required permissions, and direction/velocity ranges are verified for that model.

## Troubleshooting

- **Platform requests are rejected.** Check the peer IP against `server` and From against `server_id`. Request-URI, To and XML DeviceID must identify the same target. A changed source port is allowed when the other fields identify one target. Check the SDP destination against the registrar's IPv4 addresses and the target's `media_ips`.
- **Registration succeeds but playback stalls.** Verify the INVITE response Contact, the SIP NAT binding, PS/90000 payload type and an ACK with the INVITE sequence number within five seconds. For UDP check the configured RTP range. For TCP check the setup role, outbound firewall and media interface. Connection attempts and frame writes each have a five-second timeout.
- **Source reconnects repeatedly:** verify the URL/path and camera permissions; inspect the redacted RTSP error and set `rtsp_transport: tcp` for networks that block camera RTP/UDP.
- **No media after source recovery:** Both modes wait for a keyframe after connection, packet loss or queue overflow. Check the camera GOP interval. With a ready source, a new `auto` session waits for the next keyframe. A `main` session starts immediately and may show artifacts until the next keyframe.
- **PTZ returns CAMERA_CONTROL_FAILED:** verify the ONVIF service URL uses the same scheme, hostname and port as the configured endpoint, the profile has PTZ configuration, the camera advertises continuous velocity spaces, and ONVIF HTTP Digest/WS-Security permissions are enabled. Check camera/network logs without enabling SOAP-body debug logging.
- **One slow GB target loses frames:** each target has a bounded queue and may skip to the next random access frame; other targets are isolated from it.
