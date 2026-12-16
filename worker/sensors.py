import atexit
import multiprocessing
from concurrent.futures import ProcessPoolExecutor

from models import ROOT


def load_detector(task):
    global detector
    import mediapipe as mp

    if task == "gestures":
        vision = mp.tasks.vision
        options = vision.GestureRecognizerOptions(
            base_options=mp.tasks.BaseOptions(model_asset_path=str(ROOT / "gestures/gesture_recognizer.task")),
            running_mode=vision.RunningMode.VIDEO, num_hands=2)
        detector = vision.GestureRecognizer.create_from_options(options)
    else:
        audio = mp.tasks.audio
        options = audio.AudioClassifierOptions(
            base_options=mp.tasks.BaseOptions(model_asset_path=str(ROOT / "sounds/yamnet.tflite")),
            max_results=5, score_threshold=0.18)
        detector = audio.AudioClassifier.create_from_options(options)
    atexit.register(detector.close)


def classify_sounds(samples):
    import mediapipe as mp

    data = mp.tasks.components.containers.AudioData.create_from_array(samples, 16000)
    return [(result.timestamp_ms, category.category_name, category.score)
            for result in detector.classify(data)
            for group in result.classifications
            for category in group.categories]


def classify_hands(pixels, timestamp):
    import mediapipe as mp

    rgb = mp.Image(image_format=mp.ImageFormat.SRGB, data=pixels)
    result = detector.recognize_for_video(rgb, timestamp)
    return [(group[0].category_name.replace("_", " ").lower(), group[0].score)
            for group in result.gestures if group and group[0].category_name not in ("None", "")
            and group[0].score >= 0.55]


def sensor(task):
    return ProcessPoolExecutor(max_workers=1, mp_context=multiprocessing.get_context("spawn"),
                               initializer=load_detector, initargs=(task,))
