#!/bin/sh
set -eu
umask 077

dir="${CAMERA_HUB_CONFIG_PATH:-/app/config}"
if [ ! -d "$dir" ] || [ ! -w "$dir" ]; then
    echo "camera-hub: configuration directory is not writable by the container user" >&2
    exit 1
fi
if [ ! -e "$dir/config.yaml" ]; then
    cp /etc/camera-hub/default.yaml "$dir/config.yaml"
fi
if [ ! -d /data/broadcast-media ] || [ ! -w /data/broadcast-media ]; then
    echo "camera-hub: broadcast storage is not writable by the container user" >&2
    exit 1
fi

exec /app/camera-hub \
    -config "$dir/config.yaml" -web /app/web \
    -user-file "$dir/auth_users.json" -devices-file "$dir/devices.json" \
    -settings-file "$dir/settings.json" -embed-token-file "$dir/embed_tokens.json" \
    -broadcast-dir /data/broadcast-media \
    "$@"
