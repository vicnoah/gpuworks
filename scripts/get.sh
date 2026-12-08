#!/usr/bin/env bash
# One-line installer for the GPUWorks control plane, published as get.sh at the
# root of every distribution source by scripts/publish_dist.sh:
#
#   bash <(curl -fsSL https://dl.gpuworks.ai/get.sh)
#   bash <(curl -fsSL https://dl.gpuworks.ai/get.sh) --quiet --addr :8800
#   bash <(curl -fsSL https://dl.gpuworks.ai/get.sh) --download-only --os linux --arch arm64
#
# It picks the fastest reachable source, downloads the archive for this OS and
# architecture, checks it against SHA256SUMS, unpacks it to a temporary
# directory and runs `gpuworks install` with the arguments given here (see
# docs/reference/cli.md for them). The installer copies itself into the install
# directory, so nothing is left behind in the temporary one.
#
# Options handled here; every other argument goes to `gpuworks install`:
#   --download-only       download and verify the archive, save it with its
#                         checksum line and stop without installing
#   --download-dir DIR    where --download-only saves (default: current directory)
#   --os OS, --arch ARCH  with --download-only, fetch the archive for another
#                         platform (linux or darwin; amd64 or arm64)
#
# Environment:
#   GPUWORKS_CHANNEL  release or nightly (default: release, falling back to
#                     nightly while no release has been published)
#   GPUWORKS_SOURCE   use this source instead of probing, e.g.
#                     https://gpuworks-dl.oss-cn-shanghai.aliyuncs.com
set -euo pipefail

sources=(
  https://dl.gpuworks.ai
  https://gpuworks-dl.oss-cn-shanghai.aliyuncs.com
  https://gpuworks-dl.obs.cn-east-3.myhuaweicloud.com
)

say() { printf '==> %s\n' "$*" >&2; }
die() {
  printf 'error: %s\n' "$*" >&2
  exit 1
}

download_only="" download_dir="." want_os="" want_arch=""
install_args=()
while [ $# -gt 0 ]; do
  case "$1" in
    --download-only) download_only=1 ;;
    --download-dir | --os | --arch)
      [ $# -ge 2 ] || die "$1 needs a value"
      case "$1" in
        --download-dir) download_dir=$2 ;;
        --os) want_os=$2 ;;
        --arch) want_arch=$2 ;;
      esac
      shift
      ;;
    --download-dir=*) download_dir=${1#*=} ;;
    --os=*) want_os=${1#*=} ;;
    --arch=*) want_arch=${1#*=} ;;
    *) install_args+=("$1") ;;
  esac
  shift
done
if [ -z "$download_only" ]; then
  [ "$download_dir" = . ] && [ -z "$want_os" ] && [ -z "$want_arch" ] ||
    die "--download-dir, --os and --arch only apply with --download-only"
elif [ ${#install_args[@]} -gt 0 ]; then
  die "--download-only does not install; unexpected arguments: ${install_args[*]}"
fi

for tool in curl tar; do
  command -v "$tool" >/dev/null || die "$tool is required"
done
if command -v sha256sum >/dev/null; then
  sha256() { sha256sum "$1" | awk '{print $1}'; }
elif command -v shasum >/dev/null; then
  sha256() { shasum -a 256 "$1" | awk '{print $1}'; }
else
  die "sha256sum or shasum is required"
fi

os=$want_os arch=$want_arch
if [ -z "$os" ]; then
  case "$(uname -s)" in
    Linux) os=linux ;;
    Darwin) os=darwin ;;
    *) die "unsupported OS $(uname -s); the server runs on Linux and macOS" ;;
  esac
fi
if [ -z "$arch" ]; then
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *) die "unsupported architecture $(uname -m)" ;;
  esac
fi
case "$os" in linux | darwin) ;; *) die "unsupported --os $os; use linux or darwin" ;; esac
case "$arch" in amd64 | arm64) ;; *) die "unsupported --arch $arch; use amd64 or arm64" ;; esac

# latest <source> <channel>: the release id the channel points at, or nothing.
latest() { curl -fsSL --connect-timeout 5 --max-time 10 "$1/$2/latest" 2>/dev/null | tr -d '[:space:]'; }

channels=("${GPUWORKS_CHANNEL:-release}")
if [ -z "${GPUWORKS_CHANNEL:-}" ]; then
  channels+=(nightly)
fi

src="" channel="" id=""
if [ -n "${GPUWORKS_SOURCE:-}" ]; then
  src=${GPUWORKS_SOURCE%/}
  for c in "${channels[@]}"; do
    id=$(latest "$src" "$c") && [ -n "$id" ] && channel=$c && break
  done
  [ -n "$id" ] || die "$src serves no ${channels[*]} build"
else
  # The source answering the channel pointer fastest serves the download.
  for c in "${channels[@]}"; do
    best=""
    for s in "${sources[@]}"; do
      t=$(curl -fsS -o /dev/null --connect-timeout 5 --max-time 10 -w '%{time_total}' "$s/$c/latest" 2>/dev/null) || continue
      if [ -z "$best" ] || awk -v a="$t" -v b="$best" 'BEGIN { exit !(a < b) }'; then
        best=$t src=$s
      fi
    done
    if [ -n "$best" ] && id=$(latest "$src" "$c") && [ -n "$id" ]; then
      channel=$c
      break
    fi
  done
  [ -n "$id" ] || die "no source serves a ${channels[*]} build; check the network or set GPUWORKS_SOURCE"
fi
if [ "$channel" = nightly ] && [ -z "${GPUWORKS_CHANNEL:-}" ]; then
  say "no stable release yet; installing the nightly build"
fi

package=gpuworks-$id-$os-$arch
work=$(mktemp -d "${TMPDIR:-/tmp}/gpuworks-get.XXXXXX")
trap 'rm -rf "$work"' EXIT

say "downloading $package ($channel) from $src"
curl -fL --progress-bar -o "$work/$package.tar.gz" "$src/releases/$id/$package.tar.gz" ||
  die "$src has no $package.tar.gz"
curl -fsSL -o "$work/SHA256SUMS" "$src/releases/$id/SHA256SUMS" || die "cannot download SHA256SUMS"
want=$(awk -v f="$package.tar.gz" '$2 == f {print $1}' "$work/SHA256SUMS")
[ -n "$want" ] || die "SHA256SUMS does not list $package.tar.gz"
[ "$(sha256 "$work/$package.tar.gz")" = "$want" ] || die "$package.tar.gz does not match SHA256SUMS"
say "checksum OK"

if [ -n "$download_only" ]; then
  mkdir -p "$download_dir" || die "cannot create $download_dir"
  mv "$work/$package.tar.gz" "$download_dir/" || die "cannot write to $download_dir"
  awk -v f="$package.tar.gz" '$2 == f' "$work/SHA256SUMS" >"$download_dir/$package.tar.gz.sha256"
  say "saved $(cd "$download_dir" && pwd)/$package.tar.gz and $package.tar.gz.sha256"
  say "to install: sha256sum -c $package.tar.gz.sha256 && tar -xzf $package.tar.gz && ./$package/gpuworks install"
  exit 0
fi

tar -xzf "$work/$package.tar.gz" -C "$work"
# Under `curl ... | bash` stdin is the script itself; the installer's
# prompts read the terminal instead.
if [ ! -t 0 ] && { true </dev/tty; } 2>/dev/null; then
  "$work/$package/gpuworks" install ${install_args[@]+"${install_args[@]}"} </dev/tty
else
  "$work/$package/gpuworks" install ${install_args[@]+"${install_args[@]}"}
fi
