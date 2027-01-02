# Third-party notices

StreamBridge uses these direct Go modules. The listed licenses were checked against the pinned module source at the versions in `go.mod`.

| Module | Pinned version | License |
|---|---:|---|
| `github.com/0x524a/onvif-go` | v1.3.0 | MIT |
| `github.com/asticode/go-astits` | v1.17.0 | MIT |
| `github.com/bluenviron/gortsplib/v5` | v5.7.1 | MIT |
| `github.com/bluenviron/mediacommon/v2` | v2.10.1 | MIT |
| `github.com/datarhei/gosrt` | v0.13.0 | MIT |
| `github.com/eclipse/paho.mqtt.golang` | v1.5.2 | EPL-2.0 and Eclipse Distribution License 1.0 |
| `github.com/emiago/sipgo` | v1.7.5 | BSD-2-Clause |
| `github.com/icholy/digest` | v1.2.1 | MIT |
| `github.com/makiuchi-d/gozxing` (test only) | v0.1.1 | MIT with Apache-2.0 for the original ZXing portions |
| `github.com/pion/ice/v4` | v4.4.10 | MIT |
| `github.com/pion/rtcp` | v1.2.21 | MIT |
| `github.com/pion/rtp` | v1.10.6 | MIT |
| `github.com/pion/webrtc/v4` | v4.2.30 | MIT |
| `github.com/skip2/go-qrcode` (Standard only) | v0.0.0-20200617195104-da1b6568686e | MIT |
| `github.com/yapingcat/gomedia` | v0.0.0-20240906162731-17feea57090c | MIT |
| `golang.org/x/image` | v0.48.0 | BSD-3-Clause |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause |
| `gopkg.in/yaml.v3` | v3.0.1 | MIT and Apache-2.0 |

The Go module graph also includes transitive dependencies recorded in `go.sum`. Their license files remain with the corresponding module source; release packaging should include this notice and preserve applicable upstream notices. This list is not legal advice and should be refreshed whenever dependency versions change.

## github.com/skip2/go-qrcode

Copyright (c) 2014 Tom Harwood

Permission is hereby granted, free of charge, to any person obtaining a copy
of this software and associated documentation files (the "Software"), to deal
in the Software without restriction, including without limitation the rights
to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
copies of the Software, and to permit persons to whom the Software is
furnished to do so, subject to the following conditions:

The above copyright notice and this permission notice shall be included in
all copies or substantial portions of the Software.

THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
THE SOFTWARE.

## golang.org/x/image and golang.org/x/text

Copyright 2009 The Go Authors.

Redistribution and use in source and binary forms, with or without
modification, are permitted provided that the following conditions are
met:

   * Redistributions of source code must retain the above copyright
notice, this list of conditions and the following disclaimer.
   * Redistributions in binary form must reproduce the above
copyright notice, this list of conditions and the following disclaimer
in the documentation and/or other materials provided with the
distribution.
   * Neither the name of Google LLC nor the names of its
contributors may be used to endorse or promote products derived from
this software without specific prior written permission.

THIS SOFTWARE IS PROVIDED BY THE COPYRIGHT HOLDERS AND CONTRIBUTORS
"AS IS" AND ANY EXPRESS OR IMPLIED WARRANTIES, INCLUDING, BUT NOT
LIMITED TO, THE IMPLIED WARRANTIES OF MERCHANTABILITY AND FITNESS FOR
A PARTICULAR PURPOSE ARE DISCLAIMED. IN NO EVENT SHALL THE COPYRIGHT
OWNER OR CONTRIBUTORS BE LIABLE FOR ANY DIRECT, INDIRECT, INCIDENTAL,
SPECIAL, EXEMPLARY, OR CONSEQUENTIAL DAMAGES (INCLUDING, BUT NOT
LIMITED TO, PROCUREMENT OF SUBSTITUTE GOODS OR SERVICES; LOSS OF USE,
DATA, OR PROFITS; OR BUSINESS INTERRUPTION) HOWEVER CAUSED AND ON ANY
THEORY OF LIABILITY, WHETHER IN CONTRACT, STRICT LIABILITY, OR TORT
(INCLUDING NEGLIGENCE OR OTHERWISE) ARISING IN ANY WAY OUT OF THE USE
OF THIS SOFTWARE, EVEN IF ADVISED OF THE POSSIBILITY OF SUCH DAMAGE.
