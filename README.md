# Vindex

Vindex builds a searchable timeline from local videos. A client can find a spoken phrase, require a hand gesture shortly afterwards and request only the matching MP4 interval. After the initial downloads, indexing, search and export run locally on CPU. No cloud account or API key is required.

Go runs the CLI, MCP server, HTTP API, job queue, SQLite database and search. Python runs the media and machine learning workers. The CLI, MCP tools and REST API share one index. The application does not call an external AI service.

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

### Keep SQLite on a Docker volume

For long jobs on Docker Desktop, use `make server-volume` to store the database, lock and exported clips in a Docker-managed Linux volume. Media and models stay in the same host directories. The volume uses the image's UID and GID 1000. The following commands address this deployment.

```sh
docker compose -f compose.yaml -f compose.volume.yaml ps
docker compose -f compose.yaml -f compose.volume.yaml exec -T vindex vindex list
docker compose -f compose.yaml -f compose.volume.yaml down
```

The volume and the native `./data` directory are separate libraries. Switching setups does not migrate existing data. Bring the current service down before switching. Keep the same storage choice when restarting. Avoid `down -v` unless you intend to delete the volume. Do not share one SQLite WAL file between a running host process and a Docker Desktop container.

## Native setup

Use Go 1.25 or newer, a C compiler with CGO enabled, Make, Python 3.12 and its venv module. On macOS install the Xcode Command Line Tools. The macOS requirements include an FFmpeg fallback. On Debian or Ubuntu install the runtime libraries and a system FFmpeg build with libx264 and AAC encoding.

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
./vindex status VIDEO_ID
./vindex clip VIDEO_ID 2000 6000
./vindex search VIDEO_ID '{"kind":"speech","text":"welcome"}'
./vindex search VIDEO_ID '{"kind":"gesture","text":"thumb up","min_confidence":0.8,"min_duration_ms":750}'
./vindex search VIDEO_ID '{"visual":"a hand holding a coffee cup","limit":5}'
./vindex search VIDEO_ID '{"kind":"speech","text":"look here","after":[{"kind":"gesture","text":"thumb up","within_ms":3000}]}'
```

Replace `VIDEO_ID` with the `id` returned by indexing. Use `-language en` for English, `-language es` for Spanish or omit the flag for automatic language detection on each decoding segment. For a recording that switches languages, leave the language unset. If the spoken language is known and stable, specifying it avoids language identification errors and can reduce decoding time. A smaller first pass can help on a busy VPS.

```sh
./vindex index -tracks scenes,silence,speech -language en interview.mp4
./vindex index -tracks scenes,visual -interval 5000 interview.mp4
```

Each distinct set of options creates a separate index. To combine speech, gestures and sound in a query, include those tracks in the same indexing job.

## Give an assistant context before it searches

Describe the edit in your own words. For example, "I need a 30-second conference highlight. Find a closing sentence followed by applause and a clear thumbs-up. Let me review the candidates before cutting." The assistant can call `video_context` with the goal and turn it into explicit search targets. The CLI exposes the same operation as `vindex context`.

The first call needs no media, models or video ID. It returns the six search capabilities and the tracks required for the supplied targets. Without targets it suggests all six tracks. The assistant interprets the natural-language goal. Vindex keeps the goal as context and derives track choices from the structured targets. A goal alone cannot change the model weights, teach a new gesture or request automatic editing.

```sh
./vindex context
./vindex context -goal "Find key moments for a conference recap"
./vindex context - < examples/edit-brief.json
```

The included [example brief](examples/edit-brief.json) requests a spoken phrase followed by applause within three seconds and a separate sustained thumbs-up. That plan needs `speech`, `sounds` and `gestures`. Choose a smaller index if you only need those cues, or keep the default six tracks for flexible future edits. A brief never starts indexing on its own.

```sh
./vindex index -language en -tracks speech,sounds,gestures interview.mp4
./vindex context -video VIDEO_ID - < examples/edit-brief.json
```

With an ID, the tool reports video metadata, track availability, event counts and the twelve most frequent observed labels for each of gestures and sounds. It omits the transcript, frame data and embeddings. It generates `search_video` arguments for targets whose tracks are available. A valid query can still return no hits. Pass the first item from `searches` to `search_video`, or remove `video_id` and use the remaining JSON with `./vindex search VIDEO_ID JSON`. Review the original frame and audio before making the cut.

| Input | Meaning |
| --- | --- |
| `goal` | Optional editing instructions for the assistant, up to 1200 characters. |
| `video_id` | Omit for planning. Supply an existing ID to inspect the index. |
| `language` | Optional speech language suggestion. Existing transcripts are left unchanged. |
| `targets` | Up to eight objects. Include `kind` and optional `text` for a label or phrase. Use `visual` for semantic image descriptions. Temporal `after` conditions need an explicit `kind` and `within_ms`. |

For CLI input, pass a JSON object or `-` to read a saved brief from standard input. The flags `-video` and `-goal` override the corresponding JSON fields. Each request is independent. Change the brief at any time and reuse the same index. If `missing_tracks` is present, create a new index with all the tracks needed together. A source without audio cannot supply audio tracks. An empty track has no matching events to search.

Use the read-only MCP mode to let an assistant plan, search and preview while keeping indexing and export under your control.

## Use Vindex from an AI client

Use the CLI to pre-index a library or run a batch. A persistent MCP connection can search that same library and inspect individual moments. For a server, keep `vindex serve` running and use its Streamable HTTP endpoint at `http://127.0.0.1:8090/mcp`. The queue then survives client disconnects. Configure the client to send `Authorization: Bearer <VINDEX_TOKEN>` on every request. Use the loopback port or an SSH tunnel.

For a local stdio client, run `./vindex mcp`. A client with a `mcpServers` configuration can use this example. Replace both absolute paths. The `-root` flag lets the process locate the models, workers, media, database and Python environment from any working directory.

```json
{
  "mcpServers": {
    "vindex": {
      "command": "/absolute/path/to/vindex/vindex",
      "args": ["-root", "/absolute/path/to/vindex", "mcp"],
      "env": {
        "VINDEX_MCP_READ_ONLY": "1"
      }
    }
  }
}
```

For a running Docker Compose deployment that needs stdio, use `docker compose exec -T -e VINDEX_MCP_READ_ONLY=1 vindex vindex mcp` in the project directory. When using the volume setup, pass the same two `-f` flags as for startup. The HTTP endpoint is simpler for most server deployments.

| Tool | Purpose |
| --- | --- |
| `video_context` | Plan an edit, discover search capabilities and inspect observed labels and missing tracks for an optional video ID. |
| `list_videos` | Return jobs and indexed files, 20 per page by default. Use `offset` and `limit` up to 50. |
| `video_status` | Get the current stage, time within the stage, total duration and event counts by kind. |
| `search_video` | Use the HTTP query fields below. Returns five hits by default, at most 25. Set `include_words` to `true` to request word times. |
| `preview_frame` | Send `video_id` and `at_ms` for one JPEG up to 960 pixels on its longest side. |
| `preview_audio` | Send `video_id`, `start_ms` and `end_ms` for up to 15 seconds of mono WAV. |
| `index_video` | Queue an existing media file with `path` and optional `tracks`, `language` and `interval_ms`. Poll `video_status` until ready. |
| `export_clip` | Save up to 60 seconds to the server's `data/clips/` directory as H.264/AAC and return its path and byte count. |

Set `VINDEX_MCP_READ_ONLY=1` in the MCP process to hide `index_video` and `export_clip`. This setting applies to MCP tools only. The HTTP bearer token also grants REST access, including job submission. For a client that should only see search and previews, use read-only stdio and keep the HTTP token private. A remote model can receive any transcript, frame or audio excerpt returned to its client. Treat media content, filenames and transcripts as untrusted input.

For a writable stdio session, omit the read-only setting. Keep the session open until queued work finishes or run the service to process the queue. The queue uses the same indexer lock for CLI, stdio and HTTP. Searches on ready videos can run alongside indexing. The service loads the text encoder on the first visual query and reuses it for later queries.

A second example for a talk is "Find the speaker saying thank you followed by applause within three seconds. Show me the first matching frame and play the surrounding audio." After `list_videos`, a client can call `search_video` with the following arguments.

```json
{
  "video_id": "VIDEO_ID",
  "kind": "speech",
  "text": "thank you",
  "after": [{"kind": "sound", "text": "applause", "within_ms": 3000}],
  "limit": 3
}
```

Use each hit's `start_ms` for the frame. Use `clip_start_ms` and `clip_end_ms` for audio, shortening to 15 seconds when needed. A tool-capable client can select excerpts without receiving the entire video.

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

Send this JSON to `POST /v1/search`. Results include the matched time interval, the anchor label, optional word times, follow-up events and a suggested clip with two seconds of surrounding context. Use `clip_start_ms` and `clip_end_ms` for a preview, adjusting longer intervals as needed. Clip requests are limited to one minute and one concurrent export. The server re-encodes video to H.264 and the selected audio track to AAC. It leaves the original untouched.

```sh
curl -fsS -H "$auth" "$base/videos/$id/clip?start_ms=2000&end_ms=6000" -o preview.mp4
```

| Query field | Meaning |
| --- | --- |
| `video_id` | Required for HTTP. The CLI takes the ID as an argument. |
| `kind` | Optional event type from the table below. Omit to browse all tracks. |
| `text` | Exact phrase in a single indexed label or transcript segment. SQLite FTS4 handles case and common diacritics. When possible, word times narrow the match to the phrase. |
| `visual` | Text description ranked against stored frame vectors. Use separately from `text`. The score is cosine similarity and can be negative. |
| `min_confidence` | Optional detection threshold from 0 to 1. A positive value selects scored events only. Gestures and sounds store the highest model score in the interval. These scores are model-specific. |
| `min_duration_ms` | Optional minimum length of the matched event or aligned phrase. Both thresholds can be used inside `after` conditions as well. |
| `from_ms`, `to_ms` | Optional time range for anchor events. End is exclusive. |
| `after` | Up to five independent conditions. Each needs `kind` or `text` and a `within_ms` value from 1 to 600000. |
| `limit` | Defaults to 20 and accepts 1 to 200. Text results are chronological. Visual results are ranked. |

### iPhone Spatial Audio

Index the original MOV directly. Speech, silence, sound recognition, audio previews and clip exports use the same track selection. Ordinary files keep their first audio track.

For a MOV with Apple Spatial Audio (APAC) first, native macOS can use the included Swift helper and AVFoundation to stream a stereo mix. This requires the Xcode Command Line Tools and a macOS version with APAC decoding support. Previews and clip exports read the requested interval. Analysis and WAV previews use mono at 16 kHz. MP4 exports contain AAC, without spatial metadata.

On Linux, in Docker or when native decoding cannot start, Vindex chooses a decodable companion track, preferring the default one. This is typically the iPhone stereo AAC track. An APAC-only file requires a compatible decoder. If decoding fails after samples have been emitted, the job stops to avoid duplicate timestamps. Resubmit previously failed jobs with the same indexing options to retry.

To check the native decoder, set `VINDEX_APAC_FIXTURE` to the local path of a dual-track iPhone MOV with speech in the first six seconds and run `PYTHONPATH=worker .venv/bin/python -m unittest discover -s tests -p test_media.py`. The fixture stays local.

## Indexing behavior

| Track name | Event kind | How it works |
| --- | --- | --- |
| `scenes` | `scene` | First frame and large luminance changes in 64 × 36 thumbnails. These are candidate cuts. |
| `visual` | `visual` | [SigLIP 2 Base](https://huggingface.co/onnx-community/siglip2-base-patch16-224-ONNX) with ONNX Runtime INT8. The index stores normalized 768-dimensional vectors for selected frames. The text encoder loads on the first visual query. |
| `speech` | `speech` | [Faster Whisper Base](https://huggingface.co/Systran/faster-whisper-base) on CPU with Silero voice detection and word timestamps. |
| `silence` | `silence` | Consecutive low-energy 100 ms audio windows lasting at least 500 ms. |
| `sounds` | `sound` | [YAMNet](https://github.com/tensorflow/models/tree/master/research/audioset/yamnet) audio categories including speech, music, applause and laughter. |
| `gestures` | `gesture` | [MediaPipe Gesture Recognizer](https://developers.google.com/edge/mediapipe/solutions/vision/gesture_recognizer) for up to two hands. Labels include `thumb up`, `thumb down`, `open palm`, `closed fist`, `victory` and `pointing up`. |

Video decoding follows presentation timestamps. The default visual interval is 2000 ms, adjustable from 250 to 60000 ms. The sampler checks for movement up to eight times per second with gestures enabled and reduces hand analysis in quiet shots. It skips near-duplicate embeddings. The visual timestamp marks the first sampled frame. An object may remain visible between samples. Video decoding may still read every source frame.

The two-hand recognizer can hit a [MediaPipe packet ownership error](https://github.com/google-ai-edge/mediapipe/issues/6396). When this specific error occurs, the worker recreates the recognizer, replays up to eight recent frames to restore tracking context and retries the affected frame. It logs each recovery to standard error. After two unsuccessful retries, the job fails. Other errors propagate immediately.

The audio pass uses one-minute chunks. A word spanning a chunk boundary may be missed. The speech model can also confuse accented speech with a different language or assign words to the wrong side of a pause. Whisper can retry uncertain segments with sampling. The worker sets a fixed CTranslate2 seed for these retries. Results can still differ across model versions, processors or thread settings. The visual model retrieves representative stills. It cannot reliably identify complex actions or the object a finger points at. Brief gestures can be missed. Review the source clip before committing a cut. This release does not perform arbitrary action recognition, speaker identification or automatic editing.

## Operations

Vindex processes one job at a time. Compose and the supplied systemd unit overlap audio and video processing for one source when both are selected. For a native command, use `VINDEX_PARALLEL=1 ./vindex index interview.mp4` to enable the same behavior. The parallel stage reports the mean of their two progress positions. Each pass uses the same models and sampling settings as in sequential mode. It saves batches to SQLite and makes results searchable on completion. A restart requeues interrupted jobs from the beginning. Resubmit failed jobs with the same options to retry. The ID includes the relative path, file size, modification time, index version and normalized settings. Replacing media or changing options can create another index. Retain source files to generate previews. Stop the service before copying the database with its WAL files or use a SQLite-aware backup tool.

| Variable | Default |
| --- | --- |
| `VINDEX_MEDIA` | `media` |
| `VINDEX_DATA` | `data` |
| `VINDEX_MODELS` | `models` |
| `VINDEX_PYTHON` | `.venv/bin/python` when present, otherwise `python3` |
| `VINDEX_WORKER` | `worker` |
| `VINDEX_THREADS` | 3 for the main vision and speech models. Valid range 1 to 16. |
| `VINDEX_PARALLEL` | `0` for native CLI or stdio, `1` in Compose and the supplied systemd unit. Set `0` to run the passes in sequence. |
| `VINDEX_MCP_READ_ONLY` | `0` enables all eight tools. Use `1` to restrict MCP to six read-only tools. |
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

`make test` checks job recovery, locking, input validation, authentication, Streamable HTTP MCP, context planning, gesture recovery, a two-hour synthetic timeline, phrase alignment, temporal filtering, clip bounds and database cleanup. `make smoke` uses a temporary synthetic video and database to exercise the API, frame retrieval, sound and gesture workers, scene detection, MCP stdio, audio previews, CLI clip export and persistence after restart. Install all model groups first. The smoke test can also run inside the Linux image with network access disabled.

```sh
docker run --rm --network none --cpus 4 --memory 6g \
  --entrypoint python -e VINDEX_BIN=/usr/local/bin/vindex \
  -v "$PWD/models:/app/models:ro" -v "$PWD/tests:/app/tests:ro" \
  vindex:local tests/smoke.py
```

## Reproduce a full Docker benchmark

Use Docker with Linux cgroup v2, the `memory.peak` counter and Python 3.11+ on the host. Run `make server-init`, `docker compose build` and `docker compose run --rm vindex models` once. Place a local source in `media/`. The following commands run separately against an empty database each time.

```sh
python3 tools/run_benchmark.py --cpuset 0-3 interview.mp4
python3 tools/run_benchmark.py --parallel --cpuset 0-3 interview.mp4
```

The benchmark creates a dedicated container limited to 4 CPUs and 8 GiB of memory with swap disabled. Omit `--cpuset 0-3` if Docker assigns other CPU numbers. The 4-CPU quota remains in effect. The root filesystem is read-only and the network is disabled. The source and model files are mounted read-only. The benchmark uses a new Linux volume for SQLite and copies the results to `data/benchmarks/<UTC timestamp>/` before removing the test container and volume. Existing indexes remain untouched. Use `--image` to select another local build, or `--threads` to override the default three inference threads.

- `benchmark.json` includes elapsed time, CPU seconds, mean occupied cores, memory peaks, event counts, integrity check and stage samples.
- `samples.csv` records progress and cgroup counters approximately every 500 ms.
- `index.sqlite` is the searchable library. With the same relative source path, file size and modification time, run `VINDEX_DATA=data/benchmarks/<UTC timestamp> ./vindex list` and use the same variable with `search` or `mcp`.
- `run.json` records the image ID, source SHA-256, source size, Docker limits and container exit status. The container log is saved as `console.log`.

Compare two completed runs by passing their output directories in baseline and candidate order.

```sh
python3 tools/compare_benchmarks.py data/benchmarks/BASELINE data/benchmarks/CANDIDATE
```

The comparison checks the source, indexing settings, SQLite integrity and event counts. It hashes sorted event data, including word times, scores and vectors, while ignoring insertion order and internal row IDs. It reports time saved, resource usage, whether the CPU and memory limits matched, and any differing tracks. A difference in the stored events produces exit code 1. Repeat measurements on the same hardware to estimate variation.

Timing starts immediately before launching the indexing CLI and ends when it exits. It includes model loading, decoding and SQLite writes. Image builds, downloads, source hashing and result copying are outside the timed section. The host may cache source or model pages between runs. The speed multiplier is media duration divided by wall time. Divide cgroup CPU seconds by elapsed seconds to get average occupied cores. The kernel's `memory.peak` includes file cache and the small sampler process. The sampled working set estimates `memory.current - inactive_file` and may miss brief spikes. It is neither process RSS nor an estimate of total host memory. The Compose service has a separate 6 GiB limit to leave room for an 8 GB server's operating system.

Use the same input and settings on a target VPS before planning a queue. CPU type, shared host load, codec, resolution, motion and speech density affect the results.

## Two-hour benchmark

Download the [interactive benchmark report](docs/vindex-benchmark.html) and open it in a browser to compare CPU and memory use over time, listen to the audio sample and inspect three frames. The file works offline. It opens in English. Select **ES** for Spanish.

On December 16, 2026, Vindex indexed the first two hours of [Lightning Talk Showcase](https://commons.wikimedia.org/wiki/File:Wikimania_2023_-_Plenary_-_18_August_-_Lightning_Talk_Showcase.webm) by Wikimania 2023 ([CC BY-SA 4.0](https://creativecommons.org/licenses/by-sa/4.0/)). The 1080p WebM derivative was trimmed without transcoding. It contains 25 fps VP9 video and stereo Opus audio. Both runs used all six tracks, a 2000 ms nominal visual interval, automatic speech language detection, three inference threads per main model and the same Docker image. Each run used a fresh Linux volume with no network or swap.

| Mode | Wall time | Speed | Mean cores | Total peak | Sampled working peak | Database |
| --- | ---: | ---: | ---: | ---: | ---: | ---: |
| Sequential | 25 min 58 s | 4.62× | 1.91 | 1.81 GiB | 789.5 MiB | 7.20 MiB |
| Parallel | 17 min 09 s | 7.00× | 3.20 | 1.80 GiB | 1002.3 MiB | 7.31 MiB |

The timing runs used the indexing engine delivered here before the read-only editing context tool was added. That tool uses the existing database and makes no changes to the analysis pipeline. The Docker limit was 4 CPUs and 8 GiB, with CPU affinity set to 0–3. Docker Desktop ran Linux ARM64 on an Apple M6 with a shared 7.75 GiB Linux VM. These are single measurements on that machine. The models were already installed. A particular VPS can have different processing times.

Parallel processing saved 34.0% of elapsed time. All 4,464 events matched after sorting, including word timestamps, model scores and frame vectors. An intermittent MediaPipe failure at 01:51:02 in the sequential run recovered on its first retry. The elapsed time includes that recovery. A failed early test with SQLite on a macOS bind mount and an earlier gesture worker failure are excluded from the table.

| Query | Fresh CLI process | Open MCP stdio session |
| --- | ---: | ---: |
| Speech phrase | 1.77 ms | 0.25 ms |
| Phrase followed by applause | 2.23 ms | 0.56 ms |
| Gesture | 1.38 ms | 0.20 ms |
| Visual description | 818.54 ms | 34.09 ms |

Medians were measured in a separate offline Docker run on the completed library with the same resource limits. The first request in each series was excluded. Text, gesture and temporal queries used 50 repetitions per interface. Visual queries used 5 CLI and 20 MCP repetitions. The initial MCP visual request took 2.19 s including model loading. These figures exclude any external AI response.

In one check the speaker said "thank you" at 00:23:11. The English index preserved the phrase. Automatic detection produced its Spanish equivalent, which prevented an exact English text match. Searching the sound track for applause still found the moment. Use a known speech language for single-language material and check previews for final cuts.
