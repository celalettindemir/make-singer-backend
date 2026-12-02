"""Source separation: splits a track into vocal/drums/bass/rest with Demucs.

torch and demucs are imported only inside functions, so importing this module
(and running the default test suite) never needs them. The model loader and the
apply function are injectable for the same reason.
"""

import asyncio
import logging
import os
import subprocess
import tempfile
import threading
from collections.abc import Callable
from typing import Any

import numpy as np
from pydub import AudioSegment
from pydub.exceptions import CouldntDecodeError
from scipy.io import wavfile

from .storage import StorageService

logger = logging.getLogger("audio-service.separation")

SAMPLE_RATE = 44100
MP3_BITRATE = "256k"

# Demucs source name -> instrument value; the output order is fixed (vocal
# first, R-MST-02 relies on it).
STEM_MAP = {"vocals": "vocal", "drums": "drums", "bass": "bass", "other": "rest"}
STEM_ORDER = ["vocal", "drums", "bass", "rest"]


class SeparationUnreadable(Exception):
    """The file could not be decoded as audio, or it is empty."""


def _demucs_apply(model, input: np.ndarray, **kwargs) -> np.ndarray:
    """Runs demucs apply_model on a (1, C, N) numpy array, returns (1, S, C, N)."""
    import torch
    from demucs.apply import apply_model

    with torch.no_grad():
        output = apply_model(model, torch.from_numpy(input), **kwargs)
    return output.cpu().numpy()


def load_demucs():
    """Loads htdemucs once; torch thread count comes from TORCH_THREADS."""
    import torch
    from demucs.pretrained import get_model

    torch.set_num_threads(int(os.getenv("TORCH_THREADS", "2")))
    model = get_model("htdemucs")
    model.eval()
    return model


def separate_waveform(
    waveform: np.ndarray, model, apply_fn: Callable[..., Any] | None = None
) -> dict[str, np.ndarray]:
    """Separates a (C, N) float32 waveform into stems named by instrument."""
    waveform = np.asarray(waveform, dtype=np.float32)
    if waveform.shape[0] == 1:
        waveform = np.repeat(waveform, 2, axis=0)
    ref = waveform.mean(0)
    mean, std = float(ref.mean()), float(ref.std())
    if std < 1e-8:
        std = 1.0
    normal = ((waveform - mean) / std).astype(np.float32)

    if apply_fn is None:
        apply_fn = _demucs_apply
    output = apply_fn(
        model,
        normal[None],
        device="cpu",
        shifts=0,
        split=True,
        overlap=0.25,
        progress=False,
    )[0]
    # In place: two stem-sized temporaries less on a long track.
    output *= std
    output += mean
    result = {
        STEM_MAP[name]: np.asarray(output[i], dtype=np.float32)
        for i, name in enumerate(model.sources)
    }
    return {name: result[name] for name in STEM_ORDER}


def _decode(path: str) -> np.ndarray:
    """Decodes any audio file to (2, N) float32 at 44.1 kHz."""
    try:
        audio = AudioSegment.from_file(path)
    except (CouldntDecodeError, IndexError) as e:
        raise SeparationUnreadable(str(e)) from e
    audio = audio.set_frame_rate(SAMPLE_RATE).set_channels(2).set_sample_width(2)
    if len(audio) <= 0:
        raise SeparationUnreadable("empty audio")
    samples = np.array(audio.get_array_of_samples(), dtype=np.float32) / 32768.0
    return samples.reshape(-1, 2).T.copy()


def _write_mp3(waveform: np.ndarray, mp3_path: str) -> None:
    """Writes a temporary wav, then encodes it to 256k stereo mp3 with ffmpeg."""
    wav_path = mp3_path + ".wav"
    wavfile.write(wav_path, SAMPLE_RATE, np.clip(waveform.T, -1.0, 1.0))
    subprocess.run(
        [
            "ffmpeg", "-y", "-loglevel", "error", "-i", wav_path,
            "-ar", str(SAMPLE_RATE), "-ac", "2", "-b:a", MP3_BITRATE, mp3_path,
        ],
        check=True,
    )  # fmt: skip
    os.remove(wav_path)


class SeparationService:
    def __init__(
        self,
        storage: StorageService | None,
        load_model: Callable[[], Any] | None = None,
        threads: int = 2,
        apply_fn: Callable[..., Any] | None = None,
    ):
        self.storage = storage
        self._load_model = load_model or load_demucs
        self.threads = threads
        self._apply_fn = apply_fn
        self._model = None
        self._model_lock = threading.Lock()
        # One job at a time: demucs is CPU bound and memory hungry.
        self._order = asyncio.Semaphore(1)

    def load(self):
        """Loads the model once (thread safe); later calls return it."""
        with self._model_lock:
            if self._model is None:
                self._model = self._load_model()
            return self._model

    async def separate(self, input_key: str, output_prefix: str) -> dict:
        if not self.storage:
            raise RuntimeError("Storage service not configured")
        async with self._order:
            return await asyncio.to_thread(self._separate, input_key, output_prefix)

    def _separate(self, input_key: str, output_prefix: str) -> dict:
        model = self.load()
        ext = os.path.splitext(input_key)[1] or ".wav"
        with tempfile.TemporaryDirectory() as tmpdir:
            input = os.path.join(tmpdir, "input" + ext)
            self.storage.download_key_to_file(input_key, input)
            waveform = _decode(input)
            sure_ms = round(waveform.shape[1] * 1000 / SAMPLE_RATE)
            stems = separate_waveform(waveform, model, self._apply_fn)
            result = []
            for name in STEM_ORDER:
                mp3 = os.path.join(tmpdir, name + ".mp3")
                _write_mp3(stems[name], mp3)
                key = f"{output_prefix}{name}.mp3"
                self.storage.upload_file(key, mp3, "audio/mpeg")
                result.append({"instrument": name, "key": key})
        logger.info("separated %s: duration_ms=%d", input_key, sure_ms)
        return {"duration_ms": sure_ms, "stems": result}
