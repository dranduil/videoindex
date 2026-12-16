import json
import os
import sys
import threading
from concurrent.futures import FIRST_EXCEPTION, ThreadPoolExecutor, wait
from contextlib import ExitStack

import numpy as np

from media import FORMATS, audio_chunks
from models import MANIFEST, ROOT
from sensors import classify_hands, classify_sounds, sensor

THREADS = int(os.getenv("VINDEX_THREADS", "3"))


OUTPUT_LOCK = threading.Lock()


def send(**fields):
    line = json.dumps(fields, ensure_ascii=False, allow_nan=False)
    with OUTPUT_LOCK:
        print(line, flush=True)


class Progress:
    def __init__(self, duration, parallel):
        self.duration = duration
        self.parallel = parallel
        self.positions = {"video": 0, "audio": 0}
        self.cancelled = threading.Event()
        self.lock = threading.Lock()

    def update(self, stage, position):
        if self.cancelled.is_set():
            raise InterruptedError("Another indexing stage failed")
        with self.lock:
            self.positions[stage] = min(position, self.duration)
            if self.parallel:
                send(stage="parallel", position_ms=sum(self.positions.values()) // 2)
            else:
                send(stage=stage, position_ms=self.positions[stage])

    def run(self, name, function, args):
        self.update(name, 0)
        function(*args, self)
        self.update(name, self.duration)


def process_tracks(tasks, duration, parallel):
    progress = Progress(duration, parallel and len(tasks) == 2)
    if not progress.parallel:
        for task in tasks:
            progress.run(*task)
        return
    with ThreadPoolExecutor(max_workers=2) as executor:
        jobs = [executor.submit(progress.run, *task) for task in tasks]
        done, _ = wait(jobs, return_when=FIRST_EXCEPTION)
        for job in done:
            if job.exception() is not None:
                progress.cancelled.set()
                job.result()


def event(kind, start, end, label, **extra):
    send(kind=kind, start_ms=int(start), end_ms=max(int(start) + 1, int(end)), text=label, **extra)


class Spans:
    def __init__(self, kind, gap, minimum=0):
        self.kind = kind
        self.gap = gap
        self.minimum = minimum
        self.active = {}

    def add(self, label, start, end, score):
        self.flush(start)
        if label in self.active:
            old_start, old_end, old_score = self.active[label]
            self.active[label] = (old_start, max(old_end, end), max(score, old_score))
        else:
            self.active[label] = (start, end, score)

    def flush(self, time=float("inf")):
        for label, (start, end, score) in list(self.active.items()):
            if end + self.gap < time:
                if end - start >= self.minimum:
                    event(self.kind, start, end, label, confidence=round(float(score), 4))
                del self.active[label]


def audio_pass(path, tracks, language, duration, progress):
    with ExitStack() as stack:
        if "speech" in tracks:
            import ctranslate2
            from faster_whisper import WhisperModel

            ctranslate2.set_random_seed(42)
            transcriber = WhisperModel(str(ROOT / "speech"), device="cpu", compute_type="int8",
                                       cpu_threads=THREADS, num_workers=1, local_files_only=True)
        if "sounds" in tracks:
            classifier = stack.enter_context(sensor("sounds"))
        sounds = Spans("sound", 150)
        silence = Spans("silence", 0, 500)
        for offset, samples in audio_chunks(path):
            if offset:
                progress.update("audio", offset)
            frames = len(samples) // 1600
            if "silence" in tracks and frames:
                levels = np.mean(samples[:frames * 1600].reshape(frames, 1600) ** 2, axis=1)
                for i in np.flatnonzero(levels < 0.00003162):
                    t = offset + int(i) * 100
                    silence.add("silence", t, t + 100, 1)
            if "sounds" in tracks:
                for timestamp, label, score in classifier.submit(classify_sounds, samples).result():
                    t = offset + timestamp
                    sounds.add(label, t, min(t + 960, duration), score)
            if "speech" in tracks:
                segments, _ = transcriber.transcribe(
                    samples, language=language or None, multilingual=not language, beam_size=4, vad_filter=True,
                    word_timestamps=True, condition_on_previous_text=False)
                for seg in segments:
                    words = [{"text": w.word.strip(), "start_ms": offset + round(1000 * w.start),
                              "end_ms": offset + round(1000 * w.end)} for w in seg.words or []]
                    if seg.text.strip():
                        event("speech", offset + round(seg.start * 1000), offset + round(seg.end * 1000),
                              seg.text.strip(), words=words)
        silence.flush()
        sounds.flush()


def video_pass(container, stream, tracks, interval, duration, origin, progress):
    with ExitStack() as stack:
        if "visual" in tracks:
            from semantic import encoder, image_vector

            model = encoder("vision", THREADS)
        if "gestures" in tracks:
            hands = stack.enter_context(sensor("gestures"))

        gestures = Spans("gesture", 250)
        previous = reference = None
        scan = report = next_image = last_cut = 0
        last_hand = -1000
        step = min(interval, 125 if "gestures" in tracks else 250 if "scenes" in tracks else interval)
        stream.thread_count = min(THREADS, 2)
        for frame in container.decode(stream):
            if frame.time is None:
                continue
            t = max(0, round(1000 * frame.time) - origin)
            if t < scan:
                continue
            scan = (t // step + 1) * step
            if t >= report:
                progress.update("video", t)
                report = t + 10000
            thumb = frame.reformat(width=64, height=36, format="gray").to_ndarray().astype(np.int16)
            change = np.abs(thumb - previous) if previous is not None else None
            cut = previous is None or (change.mean() > 31 and t - last_cut >= 400)
            previous = thumb
            if cut:
                last_cut = t
                if "scenes" in tracks:
                    event("scene", t, t + 1, "shot change")
            embed = "visual" in tracks and (t >= next_image or cut)
            if embed:
                next_image = t + interval
                embed = reference is None or cut or np.abs(thumb - reference).mean() >= 2
            gesture = "gestures" in tracks and (cut or t - last_hand >= 500 or (change > 12).mean() > 0.008)
            if not (embed or gesture):
                continue
            width = min(480, frame.width)
            height = max(1, round(frame.height * width / frame.width))
            image = frame.reformat(width=width, height=height, format="rgb24").to_image()
            rotation = getattr(frame, "rotation", 0)
            if rotation:
                image = image.rotate(rotation, expand=True)
            if embed:
                reference = thumb
                event("visual", t, t + 1, "frame", vector=image_vector(model, image))
            if gesture:
                last_hand = t
                for label, score in hands.submit(classify_hands, np.array(image), t).result():
                    gestures.add(label, t, min(t + 250, duration), score)
        if previous is None:
            raise ValueError("No decodable video frames")
        gestures.flush()


def run(path, config):
    import av

    tracks = set(config["tracks"])
    if not 1 <= THREADS <= 16:
        raise ValueError("VINDEX_THREADS must be between 1 and 16")
    with av.open(path, options={"protocol_whitelist": "file", "format_whitelist": FORMATS}) as container:
        if not container.streams.video or not container.duration:
            raise ValueError("A video stream with a known duration is required")
        duration = round(container.duration / 1000)
        origin = round((container.start_time or 0) / 1000)
        audio = bool(container.streams.audio)
        send(stage="probe", duration_ms=duration, has_audio=audio)
        if not audio:
            tracks -= {"speech", "sounds", "silence"}
        if not tracks:
            raise ValueError("The selected tracks require an audio stream")
        for name in MANIFEST:
            if name.split("/")[0] in tracks and not (ROOT / name).is_file():
                raise ValueError("Missing " + name + ". Run vindex models first.")
        tasks = []
        if tracks & {"visual", "scenes", "gestures"}:
            tasks.append(("video", video_pass, (
                container, container.streams.video[0], tracks, config["interval_ms"], duration, origin)))
        if tracks & {"speech", "sounds", "silence"}:
            tasks.append(("audio", audio_pass, (path, tracks, config.get("language"), duration)))
        process_tracks(tasks, duration, os.getenv("VINDEX_PARALLEL") == "1")
    send(stage="done", position_ms=duration)


if __name__ == "__main__":
    try:
        run(sys.argv[1], json.loads(sys.argv[2]))
    except Exception as exc:
        send(stage="error", error=str(exc))
        raise
