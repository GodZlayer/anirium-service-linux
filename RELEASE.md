# Anirium Service release (Linux)

## Build

Requires Go 1.27+. CGO is disabled and the binaries are static.

```sh
./build-linux.sh
```

Produces:

- `dist/anirium-service-linux-amd64`
- `dist/anirium-service-linux-arm64`

Match the architecture to the target machine. `ffmpeg`/`ffprobe` are not needed
to build, but media features need them at runtime.

## Run

GUI mode (opens the web UI in the default browser):

```sh
./dist/anirium-service-linux-amd64
```

The service prints the UI URL (`http://127.0.0.1:PORT/ui?token=...`) to stderr
and the log, then tries `xdg-open`, `gio open`, or another installed launcher.
On a server/SSH session use headless mode instead:

```sh
./dist/anirium-service-linux-amd64 --headless --port=4004 \
  --data-dir=/var/lib/anirium --no-peer-discovery
```

Headless mode requires an absolute `--data-dir` and prints
`{"status":"listening","port":...}` when ready.

Provide `ffmpeg` and `ffprobe` in `PATH`, or bundle them as `./tools/ffmpeg`
and `./tools/ffprobe` next to the executable. Logs go to `./logs/service.log`
next to the binary, or `~/.cache/Anirium/logs/` when the directory is not
writable.

## Tests

```sh
go test ./...
```

The suite covers the API, torrent/P2P core, transcoding, subtitles and playback.
It requires `ffmpeg`/`ffprobe`.

## Packaging

Linux-only static binaries; there is no Windows installer or MSIX package.
Distribute the binary matching the target architecture.