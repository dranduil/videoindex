import base64
import json
import sys

import numpy as np
import onnxruntime as ort

from models import ROOT


def encoder(name, threads):
    options = ort.SessionOptions()
    options.intra_op_num_threads = threads
    options.inter_op_num_threads = 1
    options.add_session_config_entry("session.intra_op.allow_spinning", "0")
    path = ROOT / "visual" / (name + "_model_int8.onnx")
    return ort.InferenceSession(str(path), options, providers=["CPUExecutionProvider"])


def vector(output):
    values = output.reshape(768).astype(np.float32)
    norm = np.linalg.norm(values)
    if norm < 1e-6 or not np.isfinite(norm):
        raise ValueError("Invalid encoder output")
    return base64.b64encode((values / norm).astype("<f4").tobytes()).decode("ascii")


def image_vector(model, image):
    pixels = np.asarray(image.resize((224, 224), 2), dtype=np.float32)
    pixels = (pixels / 127.5 - 1.0).transpose(2, 0, 1)[None, ...]
    return vector(model.run(["pooler_output"], {"pixel_values": pixels})[0])


def text_server():
    from tokenizers import Tokenizer

    tokenizer = Tokenizer.from_file(str(ROOT / "visual" / "tokenizer.json"))
    tokenizer.no_padding()
    tokenizer.no_truncation()
    model = encoder("text", 1)
    for line in sys.stdin:
        text = json.loads(line).strip().lower()
        ids = tokenizer.encode(text, add_special_tokens=False).ids[:63]
        ids.append(tokenizer.token_to_id("<eos>"))
        ids.extend([tokenizer.token_to_id("<pad>")] * (64 - len(ids)))
        inputs = {"input_ids": np.array([ids], dtype=np.int64)}
        print(vector(model.run(["pooler_output"], inputs)[0]), flush=True)


if __name__ == "__main__":
    text_server()
