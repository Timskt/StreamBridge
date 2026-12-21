# Third-party notices

StreamBridge uses these direct Go modules. The listed licenses were checked against the pinned module source at the versions in `go.mod`.

| Module | Pinned version | License |
|---|---:|---|
| `github.com/0x524a/onvif-go` | v1.3.0 | MIT |
| `github.com/bluenviron/gortsplib/v5` | v5.7.1 | MIT |
| `github.com/bluenviron/mediacommon/v2` | v2.10.1 | MIT |
| `github.com/datarhei/gosrt` | v0.13.0 | MIT |
| `github.com/emiago/sipgo` | v1.7.5 | BSD-2-Clause |
| `github.com/icholy/digest` | v1.2.1 | MIT |
| `github.com/pion/ice/v4` | v4.4.10 | MIT |
| `github.com/pion/rtcp` | v1.2.21 | MIT |
| `github.com/pion/rtp` | v1.10.6 | MIT |
| `github.com/pion/webrtc/v4` | v4.2.30 | MIT |
| `github.com/yapingcat/gomedia` | v0.0.0-20240906162731-17feea57090c | MIT |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause |
| `gopkg.in/yaml.v3` | v3.0.1 | MIT and Apache-2.0 |

The Go module graph also includes transitive dependencies recorded in `go.sum`. Their license files remain with the corresponding module source; release packaging should include this notice and preserve applicable upstream notices. This list is not legal advice and should be refreshed whenever dependency versions change.
