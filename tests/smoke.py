import json
import os
import secrets
import shutil
import socket
import subprocess
import tempfile
import time
import urllib.error
import urllib.request
from contextlib import contextmanager
from pathlib import Path

import av

from mcp_stdio import client, exercise_mcp


def request(route, body=None, auth=True):
    headers = {"Authorization": "Bearer " + token} if auth else {}
    if body is not None:
        headers["Content-Type"] = "application/json"
    req = urllib.request.Request(base + route, data=json.dumps(body).encode() if body is not None else None, headers=headers)
    with urllib.request.urlopen(req, timeout=60) as response:
        if response.headers.get_content_type() == "video/mp4":
            return response.read()
        return json.load(response)


@contextmanager
def server():
    proc = subprocess.Popen([binary, "serve", "-addr", addr], env=env)
    try:
        for _ in range(100):
            if proc.poll() is not None:
                raise RuntimeError("Server stopped")
            try:
                if request("/healthz")["status"] == "ok":
                    break
            except OSError:
                time.sleep(0.1)
        else:
            raise TimeoutError("Server startup")
        yield
    finally:
        proc.terminate()
        proc.wait(timeout=20)


def generate(path):
    ffmpeg = shutil.which("ffmpeg")
    if not ffmpeg:
        from imageio_ffmpeg import get_ffmpeg_exe
        ffmpeg = get_ffmpeg_exe()
    subprocess.run([
        ffmpeg, "-loglevel", "error", "-f", "lavfi", "-i", "color=c=blue:s=320x180:r=12:d=2",
        "-f", "lavfi", "-i", "color=c=red:s=320x180:r=12:d=2",
        "-f", "lavfi", "-i", "sine=frequency=440:duration=2.8",
        "-filter_complex", "[0:v][1:v]concat=n=2:v=1:a=0[v];[2:a]apad[a]",
        "-map", "[v]", "-map", "[a]", "-c:v", "libx264", "-c:a", "aac", "-t", "4", str(path),
    ], check=True)


binary = os.getenv("VINDEX_BIN", "./vindex")
token = secrets.token_hex(32)
with socket.socket() as sock:
    sock.bind(("127.0.0.1", 0))
    addr = "127.0.0.1:" + str(sock.getsockname()[1])
base = "http://" + addr

with tempfile.TemporaryDirectory() as tmp:
    root = Path(tmp)
    env = dict(os.environ, VINDEX_DATA=str(root / "data"), VINDEX_MEDIA=tmp, VINDEX_TOKEN=token)
    generate(root / "sample.mp4")
    with server():
        try:
            request("/v1/videos", auth=False)
            raise AssertionError("Missing authentication accepted")
        except urllib.error.HTTPError as err:
            assert err.code == 401
        job = request("/v1/videos", {"path": "sample.mp4", "language": "en"})
        vid = job["id"]
        route = "/v1/videos/" + vid
        deadline = time.monotonic() + 180
        while job["status"] in ("queued", "running") and time.monotonic() < deadline:
            time.sleep(0.3)
            job = request(route)
        assert job["status"] == "ready", job
        assert job["duration_ms"] == 4000, job
        q = {"video_id": vid, "kind": "scene", "after": [{"kind": "silence", "within_ms": 1300}]}
        hits = request("/v1/search", q)
        assert len(hits) == 1 and hits[0]["start_ms"] == 2000, hits
        for color, start in [("red", 2000), ("blue", 0)]:
            result = request("/v1/search", {"video_id": vid, "visual": "a " + color + " background", "limit": 1})
            assert result[0]["start_ms"] == start, result
        target = root / "clip.mp4"
        target.write_bytes(request(route + "/clip?start_ms=1500&end_ms=3000"))
        with av.open(str(target)) as clip:
            assert abs(clip.duration - 1500000) < 120000, clip.duration
            assert clip.streams.audio and next(clip.decode(video=0)).width == 320
    with server():
        assert request("/v1/videos", {"path": "sample.mp4", "language": "en"}) == job
        assert request("/v1/search", q) == hits
    print("Passed offline indexing, search, clip export, authentication and restart checks")
    exercise_mcp(binary, env, vid)
    with server(), client(binary, dict(env, VINDEX_MCP_READ_ONLY="0")) as (call, _):
        submitted = call("index_video", path="sample.mp4", tracks=["scenes", "silence"])
        deadline = time.monotonic() + 60
        while time.monotonic() < deadline:
            shared = request("/v1/videos/" + submitted["id"])
            if shared["status"] not in ("queued", "running"):
                break
            time.sleep(0.2)
        assert shared["status"] == "ready", shared
        assert call("video_status", video_id=submitted["id"])["events"] == shared["events"]
        duplicate = request("/v1/videos", {"path": "sample.mp4", "tracks": ["silence", "scenes"]})
        assert duplicate["id"] == submitted["id"] and duplicate["status"] == "ready"
    print("Passed queue sharing between the live API and MCP stdio")
    auto = json.loads(subprocess.check_output([binary, "index", "-tracks", "speech", "sample.mp4"], env=env))
    assert auto["status"] == "ready" and not auto.get("language")
    print("Passed automatic speech language mode on a clip without spoken words")
