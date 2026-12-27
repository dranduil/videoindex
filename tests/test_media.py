import io
import os
import sys
import tempfile
import unittest
import wave
from contextlib import nullcontext
from pathlib import Path
from types import SimpleNamespace
from unittest.mock import MagicMock, patch

import media


class AudioSelectionTests(unittest.TestCase):
    def plan(self, *tags, platform="darwin", default=0, container="mov,mp4"):
        tracks = [SimpleNamespace(codec_context=SimpleNamespace(codec_tag=tag) if tag else None,
                                  disposition=int(i == default)) for i, tag in enumerate(tags)]
        source = SimpleNamespace(streams=SimpleNamespace(audio=tracks),
                                 format=SimpleNamespace(name=container))
        av = MagicMock()
        av.stream.Disposition.default = 1
        av.open.return_value = nullcontext(source)
        with patch.dict(sys.modules, {"av": av}), patch.object(sys, "platform", platform):
            result = media.audio_plan("local.mov")
        av.open.assert_called_once_with("local.mov", options={
            "protocol_whitelist": "file", "format_whitelist": media.FORMATS})
        return result

    def test_primary_track_and_silent_video(self):
        self.assertEqual(self.plan("mp4a", "mp4a", default=1), (False, 0))
        self.assertEqual(self.plan(), (False, None))

    def test_spatial_audio_and_portable_fallback(self):
        for tag in ("apac", None):
            self.assertEqual(self.plan(tag, "mp4a"), (True, 1))
            self.assertEqual(self.plan(tag, "mp4a", platform="linux"), (False, 1))
            self.assertEqual(self.plan(tag, None, "mp4a", "mp4a", default=3), (True, 3))
        self.assertEqual(self.plan(None, "Opus", container="matroska"), (False, 1))
        self.assertEqual(self.plan(None), (True, 0))

    @patch("media.ffmpeg_args", return_value=["ffmpeg"])
    @patch("media.audio_plan", return_value=(True, 1))
    def test_same_audio_for_search_preview_and_export(self, plan, binary):
        for pcm in (None, io.BytesIO(b"audio")):
            for video in (True, False):
                with self.subTest(native=pcm is not None, video=video):
                    with patch("media.apple_pcm", return_value=nullcontext(pcm)) as decoder:
                        with media.audio_input("a.mov", 327, 2937, video=video) as (args, stdin):
                            self.assertIs(stdin, pcm)
                            decoder.assert_called_once_with("a.mov", 327, 2937)
                            maps = [args[i+1] for i, value in enumerate(args) if value == "-map"]
                            expected = ["0:v:0"] if video else []
                            expected += [f"{int(video)}:a:0" if pcm else "0:a:1"]
                            self.assertEqual(maps, expected)
                            self.assertEqual("pipe:0" in args, pcm is not None)
                            self.assertEqual("0.327" in args, video or pcm is None)

    def test_unavailable_decoder_and_partial_failure(self):
        with patch("media.subprocess.Popen", side_effect=FileNotFoundError):
            with media.apple_pcm("a.mov", 0, None) as pcm:
                self.assertIsNone(pcm)
        proc = MagicMock()
        proc.stdout = io.BytesIO(b"\x01pcm")
        proc.wait.return_value = 1
        with patch("media.subprocess.Popen", return_value=proc):
            with self.assertRaisesRegex(RuntimeError, "after output"):
                with media.apple_pcm("a.mov", 0, None) as pcm:
                    self.assertEqual(pcm.read(), b"pcm")

    @patch("media.ffmpeg_args", return_value=["ffmpeg"])
    @patch("media.audio_plan", return_value=(False, None))
    def test_no_track_keeps_video_only_export(self, plan, binary):
        with media.audio_input("a.mov", 0, 1000, video=True) as (args, stdin):
            self.assertEqual(args[-2:], ["-map", "0:v:0"])
            self.assertIsNone(stdin)


@unittest.skipUnless(sys.platform == "darwin" and os.environ.get("VINDEX_APAC_FIXTURE"),
                     "Optional local iPhone MOV with speech and spatial audio")
class NativeAudioTests(unittest.TestCase):
    def test_spatial_index_seek_and_export(self):
        import av
        import numpy as np

        path = os.environ["VINDEX_APAC_FIXTURE"]
        native, fallback = media.audio_plan(path)
        self.assertTrue(native)
        self.assertGreater(fallback, 0)
        start, end = 1123, 6123
        with media.apple_pcm(path, start, end) as pcm:
            self.assertIsNotNone(pcm)
            data = pcm.read()
            self.assertEqual(len(data), (end - start) * 48 * 4)
            self.assertTrue(any(data))
        chunks = media.audio_chunks(path)
        try:
            offset, first = next(chunks)
            self.assertEqual(offset, 0)
        finally:
            chunks.close()
        with tempfile.TemporaryDirectory() as tmp:
            wav = Path(tmp) / "preview.wav"
            movie = Path(tmp) / "export.mp4"
            media.audio(path, start, end, wav)
            with wave.open(str(wav)) as f:
                self.assertEqual((f.getnchannels(), f.getframerate()), (1, 16000))
                sample = np.frombuffer(f.readframes(f.getnframes()), "<i2") / 32768.
            self.assertEqual(len(sample), (end - start) * 16)
            reference = first[start * 16:end * 16]
            self.assertGreater(np.corrcoef(reference, sample)[0, 1], .98)
            with patch.object(sys, "platform", "linux"):
                media.audio(path, start, end, wav)
            with wave.open(str(wav)) as f:
                aac = np.frombuffer(f.readframes(f.getnframes()), "<i2")
            self.assertEqual(len(aac), len(sample))
            self.assertTrue(np.any(aac))
            media.clip(path, start, end, movie)
            with av.open(str(movie)) as clip:
                self.assertEqual([s.type for s in clip.streams], ["video", "audio"])
                self.assertEqual(clip.streams.audio[0].name, "aac")
                self.assertEqual(clip.streams.audio[0].channels, 2)
                self.assertAlmostEqual(clip.duration / 1e6, (end - start) / 1000, delta=.1)
                self.assertIsNotNone(next(clip.decode(audio=0), None))
