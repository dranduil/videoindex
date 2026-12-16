import base64
import io
import json
import subprocess
import time
import wave
from contextlib import contextmanager
from pathlib import Path

import av
from PIL import Image


@contextmanager
def client(binary, env):
    proc = subprocess.Popen([binary, "mcp"], stdin=subprocess.PIPE, stdout=subprocess.PIPE, text=True, env=env)
    counter = 0

    def request(method, params, notify=False):
        nonlocal counter
        counter += 1
        payload = {"jsonrpc": "2.0", "method": method, "params": params}
        if not notify:
            payload["id"] = counter
        proc.stdin.write(json.dumps(payload) + "\n")
        proc.stdin.flush()
        if notify:
            return
        while True:
            message = json.loads(proc.stdout.readline())
            if message.get("id") == counter:
                assert "error" not in message, message
                return message["result"]

    def call(name, **arguments):
        result = request("tools/call", {"name": name, "arguments": arguments})
        assert not result.get("isError"), result
        return result.get("structuredContent") or result["content"]

    try:
        result = request("initialize", {
            "protocolVersion": "2025-11-25", "capabilities": {},
            "clientInfo": {"name": "vindex-stdio-test", "version": "1.0"},
        })
        assert result["serverInfo"]["name"] == "vindex"
        request("notifications/initialized", {}, True)
        names = {item["name"] for item in request("tools/list", {})["tools"]}
        yield call, names
    finally:
        proc.stdin.close()
        try:
            proc.wait(timeout=15)
        except subprocess.TimeoutExpired:
            proc.kill()
            proc.wait()
            raise
        assert proc.returncode == 0, proc.returncode


def exercise_mcp(binary, env, vid):
    with client(binary, dict(env, VINDEX_MCP_READ_ONLY="1")) as (call, names):
        assert "index_video" not in names and "export_clip" not in names and "video_context" in names
        goal = {"goal": "Find a shot change followed by a pause", "targets": [
            {"kind": "scene", "after": [{"kind": "silence", "within_ms": 1300}]},
        ]}
        before = call("video_context", **goal)
        assert before["suggested_tracks"] == ["scenes", "silence"] and "video" not in before
        plan = call("video_context", video_id=vid, **goal)
        assert call("search_video", **plan["searches"][0])["hits"][0]["start_ms"] == 2000
        cli_plan = json.loads(subprocess.check_output(
            [binary, "context", "-video", vid, "-"], env=env, input=json.dumps(goal).encode()))
        assert cli_plan == plan
        assert call("list_videos")["videos"][0]["id"] == vid
        assert call("video_status", video_id=vid)["events_by_kind"]["scene"] == 2
        hit = call("search_video", video_id=vid, visual="a red background", limit=1)["hits"][0]
        assert hit["start_ms"] == 2000, hit
        frame = call("preview_frame", video_id=vid, at_ms=2500)[0]
        assert frame["mimeType"] == "image/jpeg"
        image = Image.open(io.BytesIO(base64.b64decode(frame["data"])))
        red, green, blue = image.getpixel((image.width // 2, image.height // 2))
        assert red > 200 and max(green, blue) < 30
        audio = call("preview_audio", video_id=vid, start_ms=250, end_ms=1250)[0]
        assert audio["mimeType"] == "audio/wav"
        with wave.open(io.BytesIO(base64.b64decode(audio["data"]))) as wav:
            assert wav.getframerate() == 16000 and wav.getnframes() == 16000
    with client(binary, dict(env, VINDEX_MCP_READ_ONLY="0")) as (call, names):
        assert len(names) == 8
        job = call("index_video", path="sample.mp4", tracks=["scenes"])
        deadline = time.monotonic() + 30
        while job["status"] in ("queued", "running") and time.monotonic() < deadline:
            time.sleep(0.2)
            job = call("video_status", video_id=job["id"])
        assert job["status"] == "ready", job
        result = call("export_clip", video_id=job["id"], start_ms=1000, end_ms=2000)
        path = Path(result["file"])
        assert path.is_file() and path.stat().st_size == result["bytes"]
        assert path.parent == Path(env["VINDEX_DATA"]) / "clips"
        with av.open(str(path)) as media:
            assert abs(media.duration - 1000000) < 120000
        cli = json.loads(subprocess.check_output([binary, "status", job["id"]], env=env))
        assert cli["events_by_kind"]["scene"] == 2
        clip = json.loads(subprocess.check_output([binary, "clip", vid, "0", "1500"], env=env))
        assert Path(clip["file"]).stat().st_size == clip["bytes"]
    print("Passed MCP stdio, media previews, queued indexing, read-only mode and CLI interoperability")
