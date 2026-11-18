#!/bin/bash
# Build the Linux x64 CPU llama-server bundle on the Ubuntu 22.04 baseline
# (gcc 11.4.0, CMake 3.22.1, make) without root and without changing the host.
#
#   build_linux_cpu.sh fetch  ROOT
#   build_linux_cpu.sh tools  ROOT CHECKOUT ARCHIVE OUT
#   build_linux_cpu.sh build  ROOT CHECKOUT ARCHIVE OUT
#   build_linux_cpu.sh remove ROOT
#
# fetch   downloads Ubuntu Base 22.04 from cdimage.ubuntu.com into ROOT/dl and
#         checks it against Canonical's signed SHA256SUMS.
# tools   does build's unpacking and installing and stops before the compile.
# build   unpacks the base into ROOT/chroot inside a user namespace, installs
#         the toolchain there with apt, binds CHECKOUT read-only at /oa and
#         runs build_native.py materialize, build --backend cpu and pack-linux.
#         OUT receives the bundle ZIP, the manifest pack-linux wrote and
#         and linux-cpu-receipt.json: the bundle's size and SHA-256, the toolchain
#         versions, the newest glibc symbol the server needs and the package list.
# remove  deletes ROOT; mounts live only in the namespace and end with it.
#
# The host needs bash, curl, gpgv, tar, unshare and unprivileged user namespaces.
set -euo pipefail

BASE_URL="https://cdimage.ubuntu.com/ubuntu-base/releases/22.04/release"
BASE_NAME="ubuntu-base-22.04.5-base-amd64.tar.gz"
KEYRING="/usr/share/keyrings/ubuntu-archive-keyring.gpg"
PACKAGES="gcc-11 g++-11 cmake make git python3 binutils"

phase="${1:?phase: fetch, build or remove}"
root="${2:?ROOT folder}"
case "$root" in
    "$HOME"/?*) ;;
    *) echo "build_linux_cpu: ROOT lies below \$HOME" >&2; exit 2 ;;
esac

fetch() {
    mkdir -p "$root/dl"
    cd "$root/dl"
    for name in SHA256SUMS SHA256SUMS.gpg "$BASE_NAME"; do
        [ -s "$name" ] || curl -fsSL --proto '=https' -o "$name.part" "$BASE_URL/$name"
        [ -s "$name" ] || mv "$name.part" "$name"
    done
    gpgv --keyring "$KEYRING" SHA256SUMS.gpg SHA256SUMS
    grep " \*\?$BASE_NAME\$" SHA256SUMS | sed 's/ \*/  /' | sha256sum -c -
}

inside() {
    # Runs in the user namespace as its root: unpack, mount, install, build.
    set -euo pipefail
    local r="$root/chroot"
    if [ ! -e "$r/etc/os-release" ]; then
        mkdir -p "$r"
        tar -xzf "$root/dl/$BASE_NAME" -C "$r" --no-same-owner --exclude='./dev/*'
    fi
    mkdir -p "$r/oa" "$r/in" "$r/out"
    mount --rbind /dev "$r/dev"
    mount -t proc proc "$r/proc"
    mount --bind -o ro "$checkout" "$r/oa"
    mount --bind -o ro "$(dirname "$archive")" "$r/in"
    mount --bind "$out" "$r/out"
    cp -L /etc/resolv.conf "$r/etc/resolv.conf"
    chroot "$r" /usr/bin/env -i PATH=/usr/sbin:/usr/bin:/sbin:/bin HOME=/root LANG=C.UTF-8 \
        MODE="$mode" ARCHIVE="/in/$(basename "$archive")" PACKAGES="$PACKAGES" /bin/bash -euo pipefail -c '
        apt="apt-get -q -y -o APT::Sandbox::User=root -o Dpkg::Options::=--force-unsafe-io"
        $apt update
        DEBIAN_FRONTEND=noninteractive $apt install --no-install-recommends $PACKAGES
        [ "$MODE" = build ] || exit 0
        work=/work
        rm -rf "$work" && mkdir "$work"
        cp /oa/adopters/llamacpp/manifest/oa-engine.json /out/oa-engine.json
        cp /oa/adopters/llamacpp/native-inputs.json /out/native-inputs.json
        python3 -I /oa/adopters/llamacpp/build_native.py materialize --archive "$ARCHIVE" --work "$work" --git /usr/bin/git --checkout /oa
        python3 -I /oa/adopters/llamacpp/build_native.py build --platform linux-x64 --backend cpu --work "$work" \
            --cmake /usr/bin/cmake --cc /usr/bin/gcc-11 --cxx /usr/bin/g++-11 --make /usr/bin/make
        python3 -I /oa/adopters/llamacpp/build_native.py pack-linux --work "$work" --manifest /out/oa-engine.json --recipe /out/native-inputs.json
        cp "$work"/llama-*-linux-cpu-x64.zip /out/
        zip=$(ls /out/llama-*-linux-cpu-x64.zip)
        glibc=$(objdump -T "$work/build/bin/llama-server" | grep -o "GLIBC_[0-9.]*" | sort -uV | tail -1)
        glibcxx=$(objdump -T "$work/build/bin/llama-server" | grep -o "GLIBCXX_[0-9.]*" | sort -uV | tail -1)
        python3 -I - "$zip" "$glibc" "$glibcxx" <<"PY"
import hashlib, json, os, subprocess, sys
zip_path, glibc, glibcxx = sys.argv[1:4]
data = open(zip_path, "rb").read()
def first(cmd):
    return subprocess.run(cmd, capture_output=True, text=True).stdout.splitlines()[0]
rows = subprocess.run(["dpkg-query", "-W", "-f", "${Package} ${Version}\n"], capture_output=True, text=True).stdout.split("\n")
receipt = {"schema": 1, "bundle": {"name": os.path.basename(zip_path), "size": len(data), "sha256": hashlib.sha256(data).hexdigest()},
           "baseline": first(["sh", "-c", ". /etc/os-release; echo $PRETTY_NAME"]),
           "gcc": first(["gcc-11", "--version"]), "cmake": first(["cmake", "--version"]), "make": first(["make", "--version"]),
           "minimum_glibc": glibc.split("_")[1], "minimum_glibcxx": glibcxx.split("_")[1],
           "packages": sorted(r for r in rows if r)}
open("/out/linux-cpu-receipt.json", "w").write(json.dumps(receipt, indent=2) + "\n")
print(json.dumps(receipt["bundle"]))
PY
    '
}

case "$phase" in
    fetch) fetch ;;
    tools|build)
        mode="$phase"
        checkout="$(realpath "${3:?CHECKOUT}")"
        archive="$(realpath "${4:?ARCHIVE}")"
        out="${5:?OUT}"
        mkdir -p "$out"
        out="$(realpath "$out")"
        fetch
        export root checkout archive out mode PACKAGES BASE_NAME
        export -f inside
        nice -n 19 unshare --map-root-user --mount --pid --fork bash -c inside
        ;;
    remove)
        # Nothing stays mounted outside the namespace; -xdev keeps rm on ROOT's file system.
        if [ -d "$root" ]; then
            chmod -R u+w "$root"
            rm -rf --one-file-system "$root"
        fi
        ;;
    *) echo "build_linux_cpu: unknown phase $phase" >&2; exit 2 ;;
esac
