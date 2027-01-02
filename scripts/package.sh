#!/usr/bin/env bash
# Usage: [STREAMBRIDGE_VERSION=v1.2.3] ./scripts/package.sh [linux-armv7|linux-armv7-lite|linux-armv7-lite-web]
set -euo pipefail
cd "$(dirname "$0")/.."
repo_root=$PWD
export LC_ALL=C

platforms=(darwin-amd64 darwin-arm64 linux-amd64 linux-arm64 linux-armv7 windows-amd64)
targets=()
for platform in "${platforms[@]}"; do
    targets+=("$platform" "$platform-lite" "$platform-lite-web")
done
if (( $# > 0 )); then
    if (( $# != 1 )) || [[ ! $1 =~ ^[a-z0-9-]+$ || " ${targets[*]} " != *" $1 "* ]]; then
        echo "Usage: $0 [${targets[*]}]" >&2
        exit 2
    fi
    targets=("$1")
fi

files=(
    README.md LICENSE THIRD_PARTY_NOTICES.md
    configs/gateway.example.yaml configs/workflows.example.yaml
    docs/operations.md docs/architecture.md docs/protocol-matrix.md docs/configuration-matrix.md docs/acceptance-checklist.md docs/scene-director.md docs/roadmap-and-acceptance.md docs/solution-bundles.md
    docs/live-console.md docs/web-ptz.md docs/virtual-live.md docs/adaptive-image-enhancement.md docs/web-design-system.md
    docs/canvas-widgets.md docs/appearance-conditions.md docs/asset-storyboard.md docs/rtsp-idle-lifetimes.md docs/rtsp-udp-recovery.md docs/sip-port-soak.md docs/gb-topology-live.md docs/playback-timeline.md
    docs/verification.md docs/performance-soak.md docs/queue-observability.md docs/source-recovery.md docs/filter-processing.md docs/cpu.md docs/update.md docs/logging.md docs/sidebar-requirements-audit.md docs/digital-view.md docs/calendar-schedule.md docs/workflows.md docs/composite.md docs/virtual-channels.md docs/test-source.md
    deploy/systemd/streambridge.service
    deploy/macos/com.example.streambridge.plist
    deploy/windows/install.ps1 deploy/windows/task-watch.ps1
    tools/fleet/README.md tools/telemetry/README.md
)

ldflags='-s -w'
if [[ -n ${STREAMBRIDGE_VERSION:-} ]]; then
    if [[ ! $STREAMBRIDGE_VERSION =~ ^v[a-zA-Z0-9][a-zA-Z0-9._+-]*$ ]]; then
        echo 'Invalid STREAMBRIDGE_VERSION (expected a version like v1.2.3).' >&2
        exit 2
    fi
    ldflags+=" -X main.version=$STREAMBRIDGE_VERSION"
fi

if ! command -v python3 >/dev/null; then
    echo 'python3 is required to create per-edition CycloneDX SBOMs.' >&2
    exit 1
fi
python3 -m unittest scripts.test_write_sbom scripts.test_audit_packages -v
package_version=${STREAMBRIDGE_VERSION:-$(awk -F '"' '/^var version = / { print $2; exit }' cmd/gateway/main.go)}
out=${PACKAGE_DIR:-"$PWD/dist/packages"}
mkdir -p "$out"
out=$(cd "$out" && pwd)
work=$(mktemp -d "$out/.package.XXXXXXXX")
trap 'rm -rf "$work"' EXIT

# Only copy named, regular files into a fresh staging directory.
for file in "${files[@]}"; do
    if [[ ! -f $file || -L $file || -L ${file%/*} || -L ${file%%/*} ]]; then
        echo "Missing or unsafe package input: $file" >&2
        exit 1
    fi
    mkdir -p "$work/common/$(dirname "$file")"
    cp "$file" "$work/common/$file"
done

archives=()
for target in "${targets[@]}"; do
    name="streambridge-$target"
    platform=$target
    if [[ $target == *-lite-web ]]; then
        edition=liteweb
        platform=${target%-lite-web}
    elif [[ $target == *-lite ]]; then
        edition=lite
        platform=${target%-lite}
    else
        edition=standard
    fi
    goos=${platform%-*}
    goarch=${platform#*-}
    binary=streambridge
    if [[ $goarch == armv7 ]]; then
        goarch=arm
    fi
    if [[ $goos == windows ]]; then
        binary+=.exe
    fi

    echo "Packaging $target"
    cp -R "$work/common" "$work/$name"
    (
        export CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" GOARM=7
        build_flags=(-trimpath -buildvcs=false -ldflags="$ldflags")
        go_list_tags=()
        if [[ $edition == lite || $edition == liteweb ]]; then
            build_flags+=(-tags "$edition")
            go_list_tags=(-tags "$edition")
            # Check the gateway's transitive dependencies for this exact target.
            go list -deps -tags "$edition" ./cmd/gateway > "$work/lite-deps"
            excluded='^(streambridge/internal/control/onvif|github[.]com/0x524a/onvif-go|github[.]com/datarhei/gosrt|github[.]com/pion/webrtc/v4|github[.]com/eclipse/paho[.]mqtt[.]golang|golang[.]org/x/image|github[.]com/skip2/go-qrcode|github[.]com/makiuchi-d/gozxing)(/|$)'
            if [[ $edition == lite ]]; then
                excluded="^streambridge/internal/editor(/|$)|$excluded"
            fi
            if grep -E "$excluded" "$work/lite-deps" >&2; then
                echo "Unexpected optional dependency in $target" >&2
                exit 1
            fi
        fi
        go build "${build_flags[@]}" -o "$work/$name/$binary" ./cmd/gateway
        go list -deps "${go_list_tags[@]}" -json ./cmd/gateway | python3 scripts/write-sbom.py --target "$target" --version "$package_version" --output "$work/$name/sbom.cdx.json"
    )

    if [[ $goos == windows ]]; then
        archive="$name.zip"
        (cd "$work" && zip -q -X -r "$archive" "$name")
    else
        archive="$name.tar.gz"
        COPYFILE_DISABLE=1 tar -czf "$work/$archive" -C "$work" "$name"
    fi
    archives+=("$archive")
done

cd "$work"
if command -v sha256sum >/dev/null; then
    sha256sum "${archives[@]}" > SHA256SUMS
else
    shasum -a 256 "${archives[@]}" > SHA256SUMS
fi
python3 "$repo_root/scripts/audit-packages.py" "$work"
mv "${archives[@]}" SHA256SUMS "$out/"
echo "Packages written to $out"
