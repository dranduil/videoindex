import shutil
import subprocess
import sys
from contextlib import contextmanager, nullcontext
from pathlib import Path

FORMATS = "mov,matroska,webm,avi,mpegts,flv,mpeg"


def ffmpeg_args():
    binary = shutil.which("ffmpeg")
    if binary is None:
        from imageio_ffmpeg import get_ffmpeg_exe
        binary = get_ffmpeg_exe()
    return [
        binary, "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "2",
    ]


def input_args(path, offset=0):
    return ffmpeg_args() + [
        "-protocol_whitelist", "file,pipe", "-format_whitelist", FORMATS,
        "-ss", str(offset / 1000), "-i", path,
    ]


def audio_plan(path):
    """Return whether to try AVFoundation and the fallback audio ordinal."""
    import av

    with av.open(path, options={"protocol_whitelist": "file", "format_whitelist": FORMATS}) as container:
        tracks = container.streams.audio
        if not tracks:
            return False, None
        first = tracks[0].codec_context
        # Current PyAV builds expose APAC as an audio stream without a
        # codec context. Keep the established first track for normal files.
        if first is not None and first.codec_tag != "apac":
            return False, 0
        native = sys.platform == "darwin" and "mov" in container.format.name.split(",")
        candidates = [(i, track) for i, track in enumerate(tracks[1:], 1)
                      if track.codec_context is not None and track.codec_context.codec_tag != "apac"]
        for i, track in candidates:
            if track.disposition & av.stream.Disposition.default:
                return native, i
        # An external FFmpeg can support codecs missing from the PyAV build.
        return native, candidates[0][0] if candidates else 0


@contextmanager
def apple_pcm(path, start, end):
    """Stream a bounded stereo mix. Never restart a partially emitted timeline."""
    helper = Path(__file__).with_name("apac.swift")
    command = ["/usr/bin/swift", "-suppress-warnings", str(helper), path, str(start), str(end) if end is not None else "-"]
    try:
        # No read-ahead: FFmpeg inherits the file descriptor after the marker.
        proc = subprocess.Popen(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE, bufsize=0)
    except OSError:
        yield None
        return
    with proc:
        try:
            if proc.stdout.read(1) != b"\x01":
                yield None
                return
            yield proc.stdout
            proc.stdout.close()
            if proc.wait():
                raise RuntimeError("Spatial audio decoding failed after output started")
        finally:
            if proc.poll() is None:
                proc.kill()


@contextmanager
def audio_input(path, start=0, end=None, *, video=False):
    native, ordinal = audio_plan(path)
    with (apple_pcm(path, start, end) if native else nullcontext()) as pcm:
        if pcm is not None:
            args = input_args(path, start) if video else ffmpeg_args()
            args += ["-protocol_whitelist", "pipe", "-f", "s16le", "-ar", "48000", "-ac", "2",
                     "-i", "pipe:0"]
            ordinal = 0
        else:
            args = input_args(path, start)
        if video:
            args += ["-map", "0:v:0"]
        if ordinal is not None:
            source = 1 if video and pcm is not None else 0
            args += ["-map", f"{source}:a:{ordinal}"]
        elif not video:
            raise RuntimeError("No audio track")
        yield args, pcm


def audio_chunks(path):
    import numpy as np

    with audio_input(path) as (args, pcm):
        args += [
            "-vn", "-af", "aresample=async=1:first_pts=0",
            "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1",
        ]
        with subprocess.Popen(args, stdin=pcm, stdout=subprocess.PIPE) as proc:
            try:
                start = 0
                while buf := proc.stdout.read(2 * 16000 * 60):
                    samples = np.frombuffer(buf, dtype="<i2").astype(np.float32) / 32768
                    yield start, samples
                    start += len(samples) // 16
                if proc.wait():
                    raise RuntimeError("Audio decoding failed")
            finally:
                if proc.poll() is None:
                    proc.kill()


def clip(path, start, end, target):
    with audio_input(path, start, end, video=True) as (args, pcm):
        args += [
            "-t", str((end - start) / 1000),
            "-map_metadata", "-1", "-map_chapters", "-1", "-threads", "2",
            "-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2", "-pix_fmt", "yuv420p",
            "-c:v", "libx264", "-preset", "veryfast", "-crf", "22",
            "-c:a", "aac", "-movflags", "+faststart", "-f", "mp4", "-y", target,
        ]
        subprocess.run(args, stdin=pcm, check=True)


def frame(path, start, end, target):
    args = input_args(path, start) + [
        "-map", "0:v:0", "-frames:v", "1", "-an", "-threads", "1",
        "-vf", "scale=960:960:force_original_aspect_ratio=decrease", "-q:v", "3",
        "-c:v", "mjpeg", "-f", "image2", "-update", "1", "-y", target,
    ]
    subprocess.run(args, check=True)


def audio(path, start, end, target):
    with audio_input(path, start, end) as (args, pcm):
        args += [
            "-vn", "-t", str((end - start) / 1000),
            "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "wav",
            "-map_metadata", "-1", "-y", target,
        ]
        subprocess.run(args, stdin=pcm, check=True)


if __name__ == "__main__":
    functions = {"clip": clip, "frame": frame, "audio": audio}
    functions[sys.argv[1]](sys.argv[2], int(sys.argv[3]), int(sys.argv[4]), sys.argv[5])
