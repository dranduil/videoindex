import io
import unittest
from contextlib import redirect_stderr
from unittest.mock import Mock

from sensors import GestureSession

ownership_error = "Packet isn't the sole owner of the holder"


class TestGestureRecovery(unittest.TestCase):
    def test_restart_and_replay(self):
        first = Mock()
        second = Mock()
        factory = Mock(side_effect=[first, second])
        session = GestureSession(factory)
        for timestamp in range(10):
            session.recognize_for_video(f"frame-{timestamp}", timestamp)
        first.recognize_for_video.side_effect = RuntimeError(ownership_error)
        first.close.side_effect = RuntimeError(ownership_error)
        second.recognize_for_video.return_value = "open palm"
        log = io.StringIO()
        with redirect_stderr(log):
            self.assertEqual(session.recognize_for_video("frame-10", 10), "open palm")
        calls = [entry.args for entry in second.recognize_for_video.call_args_list]
        self.assertEqual(calls, [(f"frame-{i}", i) for i in range(2, 11)])
        self.assertEqual(len(session.recent), 8)
        self.assertIn("at 10 ms", log.getvalue())
        self.assertEqual(factory.call_count, 2)
        session.close()
        first.close.assert_called_once()
        second.close.assert_called_once()

    def test_limit_and_other_errors(self):
        for message, expected in [(ownership_error, 3), ("wrong dimensions", 1)]:
            with self.subTest(message=message):
                factory = Mock()
                factory.return_value.recognize_for_video.side_effect = RuntimeError(message)
                session = GestureSession(factory)
                with redirect_stderr(io.StringIO()), self.assertRaisesRegex(RuntimeError, message):
                    session.recognize_for_video("frame", 1)
                self.assertEqual(factory.call_count, expected)
