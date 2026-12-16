import shutil
import subprocess
import sys

FORMATS = "mov,matroska,webm,avi,mpegts,flv,mpeg"


def input_args(path, offset=0):
    binary = shutil.which("ffmpeg")
    if binary is None:
        from imageio_ffmpeg import get_ffmpeg_exe
        binary = get_ffmpeg_exe()
    return [
        binary, "-nostdin", "-hide_banner", "-loglevel", "error", "-threads", "2",
        "-protocol_whitelist", "file,pipe", "-format_whitelist", FORMATS,
        "-ss", str(offset / 1000), "-i", path,
    ]


def audio_chunks(path):
    import numpy as np

    args = input_args(path) + [
        "-map", "0:a:0", "-vn", "-af", "aresample=async=1:first_pts=0",
        "-ac", "1", "-ar", "16000", "-f", "s16le", "pipe:1",
    ]
    with subprocess.Popen(args, stdout=subprocess.PIPE) as proc:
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
    args = input_args(path, start) + [
        "-t", str((end - start) / 1000), "-map", "0:v:0", "-map", "0:a:0?",
        "-map_metadata", "-1", "-map_chapters", "-1", "-threads", "2",
        "-vf", "scale=trunc(iw/2)*2:trunc(ih/2)*2", "-pix_fmt", "yuv420p",
        "-c:v", "libx264", "-preset", "veryfast", "-crf", "22",
        "-c:a", "aac", "-movflags", "+faststart", "-f", "mp4", "-y", target,
    ]
    subprocess.run(args, check=True)


def frame(path, start, end, target):
    args = input_args(path, start) + [
        "-map", "0:v:0", "-frames:v", "1", "-an", "-threads", "1",
        "-vf", "scale=960:960:force_original_aspect_ratio=decrease", "-q:v", "3",
        "-c:v", "mjpeg", "-f", "image2", "-update", "1", "-y", target,
    ]
    subprocess.run(args, check=True)


def audio(path, start, end, target):
    args = input_args(path, start) + [
        "-map", "0:a:0", "-vn", "-t", str((end - start) / 1000),
        "-ac", "1", "-ar", "16000", "-c:a", "pcm_s16le", "-f", "wav",
        "-map_metadata", "-1", "-y", target,
    ]
    subprocess.run(args, check=True)


if __name__ == "__main__":
    functions = {"clip": clip, "frame": frame, "audio": audio}
    functions[sys.argv[1]](sys.argv[2], int(sys.argv[3]), int(sys.argv[4]), sys.argv[5])
