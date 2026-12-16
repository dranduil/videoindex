import hashlib
import json
import os
import shutil
import sys
import tempfile
import urllib.request
from pathlib import Path

ROOT = Path(os.getenv("VINDEX_MODELS", "models"))
MANIFEST = json.loads(Path(__file__).with_name("models.json").read_text())


def digest(path):
    with path.open("rb") as source:
        return hashlib.file_digest(source, "sha256").hexdigest()


def install(tracks):
    selected = set(tracks or ["speech", "visual", "gestures", "sounds"])
    invalid = selected - {name.split("/")[0] for name in MANIFEST}
    if invalid:
        raise ValueError("Unknown model groups: " + ", ".join(sorted(invalid)))
    for name, info in MANIFEST.items():
        if name.split("/")[0] not in selected:
            continue
        final = ROOT / name
        if final.is_file() and digest(final) == info["sha256"]:
            print("Verified", name)
            continue
        final.parent.mkdir(parents=True, exist_ok=True)
        print("Downloading", name, flush=True)
        with tempfile.NamedTemporaryFile(dir=final.parent, delete=False) as temp:
            path = Path(temp.name)
        try:
            with urllib.request.urlopen(info["url"], timeout=120) as source, path.open("wb") as out:
                shutil.copyfileobj(source, out)
            if digest(path) != info["sha256"]:
                raise ValueError("Invalid checksum for " + name)
            path.chmod(0o644)
            path.replace(final)
        finally:
            path.unlink(missing_ok=True)


if __name__ == "__main__":
    install(sys.argv[1:])
