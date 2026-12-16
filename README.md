# Vindex

Vindex builds a searchable timeline from local videos. A client can find a spoken phrase, require a hand gesture shortly afterwards and request only the matching MP4 interval. After the initial downloads, indexing, search and export run locally on CPU. No cloud account or API key is required.

Go runs the CLI, HTTP API, job queue, SQLite database and search. Python runs the media and machine learning workers. The API is the integration point for an editor or an AI assistant. The application does not call an external AI service.

## Choose a setup

| Platform | Setup |
| --- | --- |
| macOS on Apple silicon | Native or Docker Compose |
| macOS on Intel | Use the Linux amd64 Docker image. The pinned MediaPipe wheel requires Apple silicon for native macOS. |
| Linux x86-64 or ARM64 | Docker Compose or native Linux with glibc |
| Linux VPS with 4 vCPUs and 8 GB RAM | Start with Docker Compose. It limits Vindex to 4 CPUs and 6 GiB RAM and runs one indexing job at a time. |

Run commands from the repository root. Use a local filesystem for SQLite and its lock file. Keep the source videos in `media/`. The service accepts relative paths to regular files only. It rejects symlinks, paths outside that directory and remote URLs.

## Quick start on a server

Install Docker Engine, the Docker Compose plugin, Make and OpenSSL. Run the following command as the user who owns the project directory.

```sh
make server
```

This creates `media/`, `models/`, `data/` and a private `.env` file if it is missing. The file holds a random bearer token and the host UID and GID for bind mounts. The command builds the image, downloads or verifies all models and starts the service. For an existing `.env` file, supply `VINDEX_TOKEN` with at least 24 characters and set `VINDEX_UID` and `VINDEX_GID` to the owner of the mounted directories. Keep the token private.

```sh
docker compose ps
curl -fsS http://127.0.0.1:8090/healthz
docker compose logs --tail 50
docker compose down
```

The last command stops the service. Bind-mounted data and models remain on disk. Use `docker compose up -d --wait` to restart. The host listens on loopback. For a remote VPS, forward the port from your workstation with `ssh -N -L 8090:127.0.0.1:8090 user@your-server`. Place the source video in the server's `media/` directory. The API has no upload endpoint. Use one trusted library per deployment. A bearer token grants access to the entire library.

## Native setup

Use Go 1.24 or newer, a C compiler with CGO enabled, Make, Python 3.12 and its venv module. On macOS install the Xcode Command Line Tools. The macOS requirements include an FFmpeg fallback. On Debian or Ubuntu install the runtime libraries and a system FFmpeg build with libx264 and AAC encoding.

```sh
sudo apt-get update
sudo apt-get install -y build-essential ffmpeg libgl1 libegl1 libgles2 libglib2.0-0 libportaudio2 ca-certificates
```

Run the following on either platform. To select a specific interpreter, pass `PYTHON=/absolute/path/to/python3.12` to Make.

```sh
make native
make models
make test
make smoke
```

The full initial download needs about 590 MB for model files in addition to dependencies. The downloader verifies SHA-256 hashes in `worker/models.json` and installs each file atomically. To install only selected groups, run `./vindex models speech visual`. Scene and silence detection use no model weights.

## Command line

Copy a video to `media/interview.mp4` before indexing. Pass paths relative to `media/`. Standard output contains JSON results and standard error contains diagnostics. Stop the API before using the indexing command on the same database. Read-only CLI searches can run alongside the API.

```sh
./vindex index -language es interview.mp4
./vindex list
./vindex search VIDEO_ID '{"kind":"speech","text":"welcome"}'
./vindex search VIDEO_ID '{"visual":"a hand holding a coffee cup","limit":5}'
./vindex search VIDEO_ID '{"kind":"speech","text":"look here","after":[{"kind":"gesture","text":"thumb up","within_ms":3000}]}'
```

Replace `VIDEO_ID` with the `id` returned by indexing. Use `-language en` for English, `-language es` for Spanish or omit the flag for automatic detection. A smaller first pass can help on a busy VPS.

```sh
./vindex index -tracks scenes,silence,speech -language en interview.mp4
./vindex index -tracks scenes,visual -interval 5000 interview.mp4
```

Each distinct set of options creates a separate index. To combine speech, gestures and sound in a query, include those tracks in the same indexing job.

## HTTP API

For a native server, load a token explicitly. The CLI reads environment variables. Docker Compose reads `.env` automatically.

```sh
export VINDEX_TOKEN="$(openssl rand -hex 32)"
./vindex serve -addr 127.0.0.1:8090
```

For Compose, load the generated token in the client shell with `. ./.env`. For a native server, give the client the same token used to start the process. A native loopback listener may run without a token for local development. Other listen addresses require a token with at least 24 characters. Keep plain HTTP on a trusted interface.

```sh
base=http://127.0.0.1:8090/v1
auth="Authorization: Bearer $VINDEX_TOKEN"
curl -fsS -H "$auth" -H 'Content-Type: application/json' "$base/videos" \
  -d '{"path":"interview.mp4","language":"en","interval_ms":2000}'
```

Use the response ID in the next commands. Poll until `status` is `ready`. The service returns HTTP 202 for queued or running jobs, and 200 when it reuses an existing ready index.

```sh
id=VIDEO_ID
curl -fsS -H "$auth" "$base/videos/$id"
curl -fsS -H "$auth" "$base/videos"
curl -fsS -H "$auth" -H 'Content-Type: application/json' "$base/search" \
  -d "{\"video_id\":\"$id\",\"visual\":\"a red background\",\"limit\":3}"
```

For temporal search, each condition applies to the end of the same anchor event. In this example both a gesture and a laugh must begin in the three seconds after the phrase. The two follow-up events can occur in either order.

```json
{
  "video_id": "VIDEO_ID",
  "kind": "speech",
  "text": "look here",
  "after": [
    {"kind": "gesture", "text": "thumb up", "within_ms": 3000},
    {"kind": "sound", "text": "laughter", "within_ms": 3000}
  ],
  "limit": 10
}
```

Send this JSON to `POST /v1/search`. Results include the matched time interval, the anchor label, optional word times, follow-up events and a suggested clip with two seconds of surrounding context. Use `clip_start_ms` and `clip_end_ms` for a preview, adjusting longer intervals as needed. Clip requests are limited to one minute and one concurrent export. The server re-encodes video to H.264 and the first available audio track to AAC. It leaves the original untouched.

```sh
curl -fsS -H "$auth" "$base/videos/$id/clip?start_ms=2000&end_ms=6000" -o preview.mp4
```

| Query field | Meaning |
| --- | --- |
| `video_id` | Required for HTTP. The CLI takes the ID as an argument. |
| `kind` | Optional event type from the table below. Omit to browse all tracks. |
| `text` | Exact phrase in a single indexed label or transcript segment. SQLite FTS4 handles case and common diacritics. When possible, word times narrow the match to the phrase. |
| `visual` | Text description ranked against stored frame vectors. Use separately from `text`. The score is cosine similarity, not a probability. |
| `from_ms`, `to_ms` | Optional time range for anchor events. End is exclusive. |
| `after` | Up to five independent conditions. Each needs `kind` or `text` and a `within_ms` value from 1 to 600000. |
| `limit` | Defaults to 20 and accepts 1 to 200. Text results are chronological. Visual results are ranked. |

## Indexing behavior

| Track name | Event kind | How it works |
| --- | --- | --- |
| `scenes` | `scene` | First frame and large luminance changes in 64 × 36 thumbnails. These are candidate cuts. |
| `visual` | `visual` | [SigLIP 2 Base](https://huggingface.co/onnx-community/siglip2-base-patch16-224-ONNX) with ONNX Runtime INT8. The index stores normalized 768-dimensional vectors for selected frames. The text encoder loads on the first visual query. |
| `speech` | `speech` | [Faster Whisper Base](https://huggingface.co/Systran/faster-whisper-base) on CPU with Silero voice detection and word timestamps. |
| `silence` | `silence` | Consecutive low-energy 100 ms audio windows lasting at least 500 ms. |
| `sounds` | `sound` | [YAMNet](https://github.com/tensorflow/models/tree/master/research/audioset/yamnet) audio categories including speech, music, applause and laughter. |
| `gestures` | `gesture` | [MediaPipe Gesture Recognizer](https://developers.google.com/edge/mediapipe/solutions/vision/gesture_recognizer) for up to two hands. Labels include `thumb up`, `thumb down`, `open palm`, `closed fist`, `victory` and `pointing up`. |

Video decoding follows presentation timestamps. The default visual interval is 2000 ms, adjustable from 250 to 60000 ms. The sampler checks for movement up to eight times per second with gestures enabled and reduces hand analysis in quiet shots. It skips near-duplicate embeddings. The visual timestamp identifies the first sampled frame, not the full time an object was visible. Video decoding may still read every source frame.

The audio pass uses one-minute chunks. A word spanning a chunk boundary may be missed. The visual model retrieves representative stills. It cannot reliably identify complex actions or the object a finger points at. Brief gestures can be missed. Review the source clip before committing a cut. This release does not perform arbitrary action recognition, speaker identification or automatic editing.

## Operations

The API processes one job at a time. It saves batches to SQLite and makes results searchable on completion. A restart requeues interrupted jobs from the beginning. Resubmit failed jobs with the same options to retry. The ID includes the relative path, file size, modification time, index version and normalized settings. Replacing media or changing options can create another index. Retain source files to generate previews. Stop the service before copying the database with its WAL files or use a SQLite-aware backup tool.

| Variable | Default |
| --- | --- |
| `VINDEX_MEDIA` | `media` |
| `VINDEX_DATA` | `data` |
| `VINDEX_MODELS` | `models` |
| `VINDEX_PYTHON` | `.venv/bin/python` when present, otherwise `python3` |
| `VINDEX_WORKER` | `worker` |
| `VINDEX_THREADS` | 3 for the main vision and speech models. Valid range 1 to 16. |
| `VINDEX_ADDR` | `127.0.0.1:8090` natively |
| `VINDEX_PORT` | Compose host port 8090 |
| `VINDEX_TOKEN` | Optional on native loopback. Generated by `make server-init` for Compose. |

A native systemd unit is included at `deploy/vindex.service`. It assumes a dedicated `vindex` user and group, a native installation in `/opt/vindex`, readable media in `/srv/vindex/media`, and an optional root-owned `/etc/vindex.env` containing `VINDEX_TOKEN`. Systemd creates `/var/lib/vindex`. Install dependencies and model files at the final path before enabling the unit.

```sh
sudo install -m 0644 deploy/vindex.service /etc/systemd/system/vindex.service
sudo systemctl daemon-reload
sudo systemctl enable --now vindex
sudo systemctl status vindex
```

## Verification

`make test` checks job recovery, locking, input validation, authentication, phrase alignment, temporal filtering, clip bounds and database cleanup. `make smoke` uses a temporary synthetic video and database to exercise the API, frame retrieval, sound and gesture workers, scene detection, clip export and persistence after restart. Install all model groups first. The smoke test can also run inside the Linux image with network access disabled.

```sh
docker run --rm --network none --cpus 4 --memory 6g \
  --entrypoint python -e VINDEX_BIN=/usr/local/bin/vindex \
  -v "$PWD/models:/app/models:ro" -v "$PWD/tests:/app/tests:ro" \
  vindex:local tests/smoke.py
```

To measure throughput on a target VPS, time a representative source with `time ./vindex index -language en benchmark.mp4` before starting the API. Use a fresh source or database so the run measures indexing. CPU type, shared host load, video codec and speech density affect throughput. A short synthetic smoke test cannot predict full-length performance.
