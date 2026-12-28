#!/usr/bin/env sh
# Cross-compiles the static ARM64 helper and packages the module zip, update
# metadata, and changelog. Usage: ./build.sh [output-directory]

set -eu

SCRIPT_DIR=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
MODULE_DIR="$SCRIPT_DIR/module"
BACKEND_DIR="$SCRIPT_DIR/backend"
OUT_DIR=${1:-"$SCRIPT_DIR/result"}

for cmd in go zip; do
  if ! command -v "$cmd" >/dev/null 2>&1; then
    printf 'error: required command not found in PATH: %s\n' "$cmd" >&2
    exit 1
  fi
done

if [ ! -f "$MODULE_DIR/module.prop" ]; then
  printf 'error: module.prop was not found at %s\n' "$MODULE_DIR/module.prop" >&2
  exit 1
fi

read_prop() {
  key=$1
  while IFS= read -r line || [ -n "$line" ]; do
    case "$line" in
      "$key="*)
        printf '%s\n' "${line#*=}"
        return 0
        ;;
    esac
  done < "$MODULE_DIR/module.prop"
  return 1
}

module_id=$(read_prop id || true)
version=$(read_prop version || true)
version_code=$(read_prop versionCode || true)
update_json=$(read_prop updateJson || true)

if [ -z "$module_id" ] || [ -z "$version" ] || [ -z "$version_code" ] || [ -z "$update_json" ]; then
  printf 'error: module.prop must define id, version, versionCode, and updateJson\n' >&2
  exit 1
fi

case "$version_code" in
  ''|*[!0-9]*)
    printf 'error: module.prop versionCode must be an integer\n' >&2
    exit 1
    ;;
esac
version_code=$(printf '%s' "$version_code" | sed 's/^0*//')
[ -n "$version_code" ] || version_code=0

case "$update_json" in
  */releases/latest/download/update.json)
    repo_url=${update_json%/releases/latest/download/update.json}
    ;;
  *)
    printf 'error: module.prop updateJson must end with /releases/latest/download/update.json\n' >&2
    exit 1
    ;;
esac

case "$OUT_DIR" in
  /*) ;;
  *) OUT_DIR="$PWD/$OUT_DIR" ;;
esac
mkdir -p "$OUT_DIR"
OUT_DIR=$(CDPATH= cd -- "$OUT_DIR" && pwd)

WORK_DIR=$(mktemp -d "${TMPDIR:-/tmp}/tsm-build.XXXXXX")
cleanup() {
  rm -rf "$WORK_DIR"
}
trap cleanup EXIT HUP INT TERM

# Cross-compile a static Linux ARM64 binary. CGO is disabled so the result
# has no runtime shared-library or cross-compiler dependencies.
export CGO_ENABLED=0
export GOOS=linux
export GOARCH=arm64
export GOTOOLCHAIN=local
export GOCACHE="${GOCACHE:-$WORK_DIR/go-cache}"

printf 'Building static linux/arm64 helper...\n'
(
  cd "$BACKEND_DIR"
  go build -trimpath -ldflags="-s -w" -o "$WORK_DIR/tsm" .
)

STAGE_DIR="$WORK_DIR/module"
mkdir -p "$STAGE_DIR"
cp -R "$MODULE_DIR/." "$STAGE_DIR/"

rm -rf "$STAGE_DIR/bin"
mkdir -p "$STAGE_DIR/bin"
install -m 0755 "$WORK_DIR/tsm" "$STAGE_DIR/bin/tsm"
chmod 0755 "$STAGE_DIR/service.sh" "$STAGE_DIR/uninstall.sh"

# Record the banner filename in the packaged module.prop if one is present.
banner_name=""
for banner_path in "$STAGE_DIR"/banner.*; do
  [ -e "$banner_path" ] || continue
  banner_name=$(basename "$banner_path")
  break
done
if [ -n "$banner_name" ] && ! grep -q '^banner=' "$STAGE_DIR/module.prop"; then
  if [ -s "$STAGE_DIR/module.prop" ] && [ "$(tail -c 1 "$STAGE_DIR/module.prop" | wc -l)" -eq 0 ]; then
    printf '\n' >> "$STAGE_DIR/module.prop"
  fi
  printf 'banner=%s\n' "$banner_name" >> "$STAGE_DIR/module.prop"
fi

zip_name="${module_id}_${version}.zip"
zip_path="$OUT_DIR/$zip_name"
rm -f "$zip_path"
(
  cd "$STAGE_DIR"
  zip -q -r "$zip_path" .
)

json_escape() {
  printf '%s' "$1" | sed -e 's/\\/\\\\/g' -e 's/"/\\"/g'
}

zip_url="$repo_url/releases/latest/download/$zip_name"
changelog_url="$repo_url/releases/latest/download/CHANGELOG.md"

cat > "$OUT_DIR/update.json" <<EOF
{
  "version": "$(json_escape "$version")",
  "versionCode": $version_code,
  "zipUrl": "$(json_escape "$zip_url")",
  "changelog": "$(json_escape "$changelog_url")"
}
EOF

cp "$SCRIPT_DIR/CHANGELOG.md" "$OUT_DIR/CHANGELOG.md"

printf 'Built %s\n' "$zip_path"
printf 'Wrote %s\n' "$OUT_DIR/update.json"
printf 'Wrote %s\n' "$OUT_DIR/CHANGELOG.md"
