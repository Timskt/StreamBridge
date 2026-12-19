# Protocol and compatibility matrix

StreamBridge repacketizes the original encoded streams. The following profile describes the gateway implementation.

| Layer | Initial support | Notes / limitations |
|---|---|---|
| RTSP client | RTSP and RTSPS URL parsing; auto, TCP-interleaved, or UDP transport selection | One client per configured source. UDP auto mode may fall back to TCP when media does not arrive. |
| RTSP video | H.264 and H.265 RTP depacketization | The source waits for a random access frame before marking media ready. The gateway caches SPS/PPS (also VPS for H.265) from SDP and in-band updates, then supplies them at each random access frame. |
| RTSP audio | G.711 A-law and μ-law RTP payloads | The gateway selects one recognized G.711 track when available. |
| SIP registration | UDP REGISTER, Digest 401/407, 423 Min-Expires, MESSAGE Keepalive | Stable Call-ID per target with increasing CSeq across retries, renewals and deregistration. Renew at two thirds of the granted lifetime using Contact expires, then Expires, then the request value. |
| SIP routing | Platform IP and From identity, registration/device/channel IDs and XML DeviceID | The source port can break a tie among matching targets. The SIP transport is UDP. |
| SIP dialogs | INVITE, ACK, BYE and CANCEL | Call-ID and both tags identify a call. ACK must repeat the INVITE CSeq within five seconds. BYE must advance it. CANCEL must identify a pending INVITE transaction. Unknown BYE or late CANCEL receives 481. |
| SIP SDP | One RTP/AVP or TCP/RTP/AVP video stream, sendonly answer | Select a dynamic PS/90000 payload in the offer. PT 96 may omit rtpmap. Preserve the offered y= SSRC when present. The destination must match a registrar IPv4 address or an explicit entry in the target's `media_ips`. |
| MANSCDP XML | UTF-8, including plain ASCII | ASCII-only queries and controls can also declare GB2312, GBK or GB18030. Use UTF-8 for non-ASCII text. |
| MANSCDP Catalog | Single configured channel in response | PTZType is 1 for a source with ONVIF configured and 0 otherwise. |
| MANSCDP DeviceControl | PTZCmd directions, diagonals, zoom and stop | Other commands, presets, focus and iris return an explicit unsupported/error result. |
| Camera control | ONVIF PTZ ContinuousMove and Stop | Uses advertised continuous velocity ranges, HTTP Digest challenge handling and WS-Security UsernameToken. Device must provide a PTZ-enabled profile. No automatic ISAPI fallback. |
| GB media output | MPEG-PS over RTP/UDP or active RTP/TCP | Each RTSP source has one PS muxer and a shared audio/video timeline that spans reconnects. Bounded queues deliver PS data to sessions with independent sockets, RTP sequences and SSRCs. |
| TCP setup | RFC 4145 active answer to passive or actpass | New connection after ACK. RFC 4571 framing prefixes each RTP packet with a two-byte big-endian length. The gateway supports the dialing role only. |
| Installation | CGO-disabled Go binary | Linux amd64/arm64/ARMv7, Windows amd64, macOS amd64/arm64 build targets. No FFmpeg runtime. |

## Verification scope

An authorized live test covered one RTSP/TCP main stream, SIP/UDP Digest registration, renewals, Keepalive, INVITE, ACK and active TCP delivery to a separate media host. Opening the platform's HTTP-FLV stream triggered a fresh INVITE. The returned stream decoded as H.264 at 1920×1080 and 25 fps with mono G.711 A-law at 8 kHz. The viewer confirmed the picture. The platform closed the media connection after playback. The test captured no SIP BYE.

In a second live test the same SIP server registered two device IDs. Two simultaneous HTTP-FLV requests produced two TCP outputs from a single RTSP connection. Both 34-second samples decoded into 854 video frames and 858 audio frames each. The platform closed both TCP connections and acknowledged both deregistrations.

Automated tests use local RTSP, SIP, ONVIF and RTP endpoints. They cover dialog teardown by BYE, CANCEL matching, timeout cleanup, Catalog, PTZ translation and the other media profiles.

Device-specific checks still include H.265 and G.711 μ-law playback, UDP media routing, platform Catalog handling and physical camera control with independently authorized ONVIF credentials.
