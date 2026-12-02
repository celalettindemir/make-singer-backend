"""Render edilen sarkinin gercek temposu.

Suno istenen BPM'e uymaz; mobil metronom ve geri sayim bu olcumu kullanir.
estimate_tempo saf fonksiyondur (numpy, ffmpeg yok): spektral aki ile vurus
baslangiclarini cikarir, otokorelasyonda en guclu periyodu arar.
"""

import os
import tempfile
from typing import Any

import numpy as np
from pydub import AudioSegment

from .analysis import mono_samples
from .storage import StorageService

ESTIMATE_RATE = 22050
HOP_S = 0.01
MIN_BPM = 60
MAX_BPM = 180
# Sarkilarin cogu bu civarda; ikiye katlanmis/yarilanmis tempo arasinda
# kararsiz kalindiginda olcek buna yakin olani secer.
PREFERRED_BPM = 110
MIN_DURATION_S = 4.0


def _onset_strength(samples: np.ndarray, sample_rate: int) -> np.ndarray:
    """Pencereli log genlik spektrumunun pozitif farki (spektral aki)."""
    step = max(1, round(HOP_S * sample_rate))
    window = 4 * step
    count = (len(samples) - window) // step
    if count <= 1:
        return np.zeros(0)
    frames = np.lib.stride_tricks.sliding_window_view(samples, window)[::step][:count]
    spectrum = np.log1p(np.abs(np.fft.rfft(frames * np.hanning(window), axis=1)) * 100)
    return np.maximum(np.diff(spectrum, axis=0), 0).sum(axis=1)


def estimate_tempo(samples: np.ndarray, sample_rate: int) -> float | None:
    """Mono -1..1 orneklerden BPM; ritim bulunamazsa None."""
    if len(samples) < MIN_DURATION_S * sample_rate:
        return None
    flux = _onset_strength(np.asarray(samples, dtype=np.float64), sample_rate)
    flux = flux - flux.mean()
    if flux.size == 0 or not np.any(flux):
        return None

    size = 1 << int(np.ceil(np.log2(2 * len(flux))))
    spectrum = np.fft.rfft(flux, size)
    autocorr = np.fft.irfft(spectrum * np.conj(spectrum))[: len(flux)]
    if autocorr[0] <= 0:
        return None
    autocorr = autocorr / autocorr[0]

    frame_rate = 1.0 / HOP_S
    lags = np.arange(int(frame_rate * 60 / MAX_BPM), int(frame_rate * 60 / MIN_BPM) + 1)
    lags = lags[2 * lags < len(autocorr)]
    if lags.size == 0:
        return None
    # A beat period repeats at twice its length too; a single bar or a half
    # beat period falls behind in this sum.
    score = autocorr[lags] + 0.5 * autocorr[2 * lags]
    bpms = 60 * frame_rate / lags
    score = score * np.exp(-0.5 * np.log2(bpms / PREFERRED_BPM) ** 2)
    best = int(np.argmax(score))
    if score[best] <= 0:
        return None

    lag = float(lags[best])
    if 0 < best < len(score) - 1:
        a, b, c = score[best - 1], score[best], score[best + 1]
        denominator = a - 2 * b + c
        if denominator != 0:
            lag += 0.5 * (a - c) / denominator
    return round(60 * frame_rate / lag, 1)


class TempoService:
    """R2'deki bir sarkinin temposunu olcer."""

    def __init__(self, storage: StorageService | None = None):
        self.storage = storage

    async def measure(self, input_key: str) -> dict[str, Any]:
        if not self.storage:
            raise RuntimeError("Storage service not configured")

        ext = os.path.splitext(input_key)[1] or ".mp3"
        with tempfile.TemporaryDirectory() as tmpdir:
            input = os.path.join(tmpdir, "input" + ext)
            self.storage.download_key_to_file(input_key, input)
            audio = AudioSegment.from_file(input)

        audio = audio.set_channels(1).set_frame_rate(ESTIMATE_RATE)
        return {"bpm": estimate_tempo(mono_samples(audio), ESTIMATE_RATE)}
