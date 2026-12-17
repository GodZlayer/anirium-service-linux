# Anirium Service (Linux)

Torrent/media service with a local web UI. This tree builds for Linux only.

## Requirements

- Go 1.27+
- Linux (amd64 or arm64)
- ffmpeg/ffprobe at runtime (in `PATH` or `./tools`)

## Build

```sh
./build-linux.sh
```

Produces static binaries:

- `dist/anirium-service-linux-amd64`
- `dist/anirium-service-linux-arm64`

## Run

GUI mode (opens the web UI in the default browser):

```sh
./dist/anirium-service-linux-amd64
```

Headless mode (server/SSH):

```sh
./dist/anirium-service-linux-amd64 --headless --port=4004 \
  --data-dir=/var/lib/anirium --no-peer-discovery
```

See [RELEASE.md](RELEASE.md) for details.