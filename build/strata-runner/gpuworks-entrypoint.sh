#!/bin/sh
# GPUWorks callable adapter for the official Strata 0.2 image.
#
# The platform starts the container as
#   gpuworks-entrypoint.sh --model <read-only model mount> --host <bind> --port <api port> [template args] [user args]
# and this script turns that into Strata's two steps:
#   1. setup.py --yes --no-start ...  writes a run config for the model files,
#      the cards and the options (context, KV format, pictures, slots);
#   2. strata serve --config ...      runs the inference server in the
#      foreground, where the platform supervises it.
#
# Argument rules:
#   --model PATH      the platform's model mount (the first --model with a
#                     value that is a path); its .gguf / .strata files are
#                     linked into a writable folder, so setup's finish marks
#                     never touch the read-only mount and nothing is downloaded
#                     for the weights.
#   --model=NAME      the size setup prepares (IQ2_XS, Q2_0, SQ-15, ...).
#   --parallel N      requests decoded together (batch slots, 1..8). The last
#                     one wins, so a user's --parallel overrides the template's.
#   --batch-groups, --max-queue, --queue-timeout
#                     serving options, handed to `strata serve`.
#   --batch-mtp       every slot drafts with the MTP draft layer (the server's
#                     STRATA_BATCH_MTP=1); goes with --mtp on --drafter mtp.
#   --served-model-name NAME
#                     the name clients ask for (the platform's served name).
#                     It is written into the run config's "aliases": Strata
#                     refuses a requested name that looks like one of its own
#                     model IDs (qwen3.8-flash-next-..., inkling-2-mini-...,
#                     hy4-flash-...) unless it is the loaded model or an alias.
#   --ram-experts-gb auto|setup|N
#                     Hy4-Flash only: the host-RAM tier for the experts the
#                     card does not hold. auto (the default) raises setup's
#                     value to what this node can hold, so no expert is read
#                     from the SSD on every use; setup keeps setup's value;
#                     N is N GiB. See gpuworks-ram-tier.py.
#   --gpu / --gpus    ignored: the cards are the ones the platform assigned,
#                     read from CUDA_VISIBLE_DEVICES, which the container
#                     runtime sets to the numbers nvidia-smi shows inside the
#                     container.
#   anything else     handed to setup.py unchanged (--context, --kv, --vision,
#                     --kv-streaming, --mtp, --drafter, --family, ...). setup
#                     keeps the last of repeated options, so user args win.
set -eu

STRATA_HOME="${GPUWORKS_STRATA_HOME:-/opt/strata/terminal}"
PY="$STRATA_HOME/python/bin/python3"
STRATA="$STRATA_HOME/bin/strata"
DATA="${GPUWORKS_STRATA_DATA:-/data}"
# Where Strata keeps its components and state (the official image sets these;
# kept here so the adapter does not depend on that image's environment).
export STRATA_COMPONENTS_DIR="${STRATA_COMPONENTS_DIR:-/opt/strata/components}"
export STRATA_INSTALL_DIR="${STRATA_INSTALL_DIR:-$DATA/install}"
export XDG_STATE_HOME="${XDG_STATE_HOME:-$DATA/state}"
export XDG_CONFIG_HOME="${XDG_CONFIG_HOME:-$DATA/config}"
export STRATA_IN_DOCKER="${STRATA_IN_DOCKER:-1}"
# The bundle's own setup mode (what `strata launch` uses): the Python packages
# and the engines come with the image; setup installs and compiles nothing, it
# prepares the model files and writes a run config naming the bundled engine.
export STRATA_CONTROL_INSTALL=1
export PYTHONUNBUFFERED=1 PYTHONNOUSERSITE=1 LANG="${LANG:-C.UTF-8}"

say() { printf 'gpuworks-entrypoint: %s\n' "$*"; }
die() { printf 'gpuworks-entrypoint: %s\n' "$*" >&2; exit 2; }

MODEL_DIR=""
HOST=0.0.0.0
PORT=8080
PARALLEL=""
SERVED_NAME=""
RAM_TIER=auto
SETUP_ARGS=""
SERVE_ARGS=""

add_setup() { SETUP_ARGS="$SETUP_ARGS $1"; }
add_serve() { SERVE_ARGS="$SERVE_ARGS $1"; }

while [ $# -gt 0 ]; do
  case "$1" in
    --model)
      [ $# -ge 2 ] || die "--model needs a value"
      case "$2" in
        /*) [ -z "$MODEL_DIR" ] && MODEL_DIR="$2" || add_setup "--model=$2" ;;
        *) add_setup "--model=$2" ;;
      esac
      shift 2 ;;
    --host) HOST="$2"; shift 2 ;;
    --host=*) HOST="${1#--host=}"; shift ;;
    --port) PORT="$2"; shift 2 ;;
    --port=*) PORT="${1#--port=}"; shift ;;
    --parallel) PARALLEL="$2"; shift 2 ;;
    --parallel=*) PARALLEL="${1#--parallel=}"; shift ;;
    --batch-groups|--max-queue|--queue-timeout) add_serve "$1 $2"; shift 2 ;;
    --batch-groups=*|--max-queue=*|--queue-timeout=*) add_serve "$1"; shift ;;
    --batch-mtp) export STRATA_BATCH_MTP=1; shift ;;
    --served-model-name) SERVED_NAME="$2"; shift 2 ;;
    --served-model-name=*) SERVED_NAME="${1#--served-model-name=}"; shift ;;
    --ram-experts-gb) RAM_TIER="$2"; shift 2 ;;
    --ram-experts-gb=*) RAM_TIER="${1#--ram-experts-gb=}"; shift ;;
    --gpu|--gpus) say "ignoring $1 $2: Strata runs on the cards the platform assigned"; shift 2 ;;
    --gpu=*|--gpus=*) say "ignoring $1: Strata runs on the cards the platform assigned"; shift ;;
    *) add_setup "$1"; shift ;;
  esac
done

[ -n "$MODEL_DIR" ] || die "no --model PATH (the platform's model mount) was given"
[ -e "$MODEL_DIR" ] || die "the model mount $MODEL_DIR does not exist"
case "$PARALLEL" in
  ""|auto) PARALLEL="" ;;
  *[!0-9]*) die "--parallel $PARALLEL is not a number of slots (1..8)" ;;
esac

# The engines are built for AVX2 (the CPU computes the experts that do not fit
# in VRAM): say so before setup when the CPU lacks it, instead of leaving an
# "illegal instruction" exit unexplained.
if [ -r /proc/cpuinfo ] && grep -q '^flags' /proc/cpuinfo && ! grep -m1 '^flags' /proc/cpuinfo | grep -qw avx2; then
  say "WARNING: this CPU has no AVX2; Strata's engines are built for AVX2 and may stop with 'illegal instruction'"
fi

# The model files: every .gguf / .strata below the mount (a template download
# keeps the repository layout, so a quantization subfolder sits below the root),
# linked flat into a writable folder.
FARM="$DATA/gpuworks-model"
rm -rf "$FARM"
mkdir -p "$FARM" "$STRATA_INSTALL_DIR" "$XDG_STATE_HOME" "$XDG_CONFIG_HOME" "$DATA/Strata-data"
found=0
for f in $(find -L "$MODEL_DIR" -type f \( -name '*.gguf' -o -name '*.strata' \) | sort); do
  ln -sfn "$f" "$FARM/$(basename "$f")"
  found=$((found + 1))
done
[ "$found" -gt 0 ] || die "no .gguf or .strata file under $MODEL_DIR"
# Tokenizer and config files beside native .strata packs (Inkling-2-Mini) go
# along with them.
for f in $(find -L "$MODEL_DIR" -maxdepth 2 -type f \( -name 'tokenizer*.json' -o -name 'chat_template.jinja' -o -name 'config.json' -o -name 'generation_config.json' -o -name 'special_tokens_map.json' \)); do
  ln -sfn "$f" "$FARM/$(basename "$f")"
done
say "$found model file(s) from $MODEL_DIR"

# The assigned cards, as nvidia-smi numbers them in this container.
CARDS=""
if [ -n "${CUDA_VISIBLE_DEVICES:-}" ]; then
  CARDS=$(printf '%s' "$CUDA_VISIBLE_DEVICES" | tr -d ' ')
elif [ -n "${NVIDIA_VISIBLE_DEVICES:-}" ] && [ "${NVIDIA_VISIBLE_DEVICES}" != "all" ]; then
  CARDS=$(nvidia-smi --query-gpu=index --format=csv,noheader 2>/dev/null | tr -d ' ' | paste -sd, -)
fi
case "$CARDS" in
  "") CARD_ARGS="" ;;
  *,*) CARD_ARGS="--gpus $CARDS" ;;
  *) CARD_ARGS="--gpu $CARDS" ;;
esac
# setup and the engine number cards as nvidia-smi does; a CUDA_VISIBLE_DEVICES
# left in place would renumber them a second time inside the engine.
unset CUDA_VISIBLE_DEVICES

PAR_ARGS=""
[ -n "$PARALLEL" ] && PAR_ARGS="--parallel $PARALLEL"

say "setup: ${CARD_ARGS:-all cards}${PARALLEL:+, $PARALLEL slot(s)},$SETUP_ARGS"
# Run configs from an earlier start of this container are made again: the
# options may have changed.
rm -f "$STRATA_INSTALL_DIR"/strata-*.json
# The engines are the ones this image was built with: setup's update feed
# points at an empty folder, so a start never fetches a newer engine package
# (it keeps the installed one when the feed has nothing). A --feed in the
# arguments comes later and wins.
NOFEED="$DATA/gpuworks-no-feed"
mkdir -p "$NOFEED"
# shellcheck disable=SC2086
"$PY" "$STRATA_HOME/setup.py" --yes --no-start --data-dir "$DATA/Strata-data" --gguf-dir "$FARM" \
  --experimental-speed-projection off --feed "$NOFEED" $CARD_ARGS $PAR_ARGS $SETUP_ARGS

CFG=$(ls -t "$STRATA_INSTALL_DIR"/strata-*.json 2>/dev/null | head -1)
[ -n "$CFG" ] || die "setup wrote no run config under $STRATA_INSTALL_DIR"
if [ -n "$SERVED_NAME" ]; then
  "$PY" - "$CFG" "$SERVED_NAME" <<'PYEOF' || die "could not add the served name to $CFG"
import json, sys
path, name = sys.argv[1], sys.argv[2]
with open(path, encoding="utf-8-sig") as f:
    cfg = json.load(f)
aliases = cfg.get("aliases") or []
if isinstance(aliases, str):
    aliases = [a.strip() for a in aliases.split(",") if a.strip()]
if name not in aliases:
    aliases.append(name)
cfg["aliases"] = aliases
with open(path, "w", encoding="utf-8") as f:
    json.dump(cfg, f, indent=2)
PYEOF
  say "answering to the served name $SERVED_NAME"
fi
"$PY" "$(dirname "$0")/gpuworks-ram-tier.py" "$CFG" "$RAM_TIER" || die "could not size the RAM tier in $CFG"
say "serving $(basename "$CFG") on $HOST:$PORT"
# shellcheck disable=SC2086
exec "$STRATA" serve --config "$CFG" --host "$HOST" --port "$PORT" $PAR_ARGS $SERVE_ARGS
