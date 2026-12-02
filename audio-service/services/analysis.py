"""Kesfet yayinlari icin dalga formu ve 30 sn onizleme uretimi.

Saf fonksiyonlar (peak_values, loudest_rms_window) numpy dizisi
uzerinde calisir ve ffmpeg istemez; AnalysisService dosyayi R2'den indirir,
pydub ile cozer ve onizlemeyi mp3 olarak geri yukler.
"""

import os
import tempfile
from typing import Any

import numpy as np
from pydub import AudioSegment

from .storage import StorageService

PREVIEW_BIT_RATE = "192k"


def peak_values(samples: np.ndarray, count: int) -> list[float]:
    """Mono ornekleri `adet` esit parcaya boler, her parcanin mutlak tepe
    degerini alir ve en yuksek tepeye gore 0-1 araligina normalize eder.

    Sessiz ya da bos girdide `adet` sifir doner; dizi her zaman `adet`
    uzunlugundadir.
    """
    if count <= 0:
        return []
    absolute = np.abs(np.asarray(samples, dtype=np.float64))
    if absolute.size == 0:
        return [0.0] * count
    chunks = np.array_split(absolute, count)
    peaks = np.array([p.max() if p.size else 0.0 for p in chunks])
    highest = peaks.max()
    if highest <= 0:
        return [0.0] * count
    return [float(round(t / highest, 4)) for t in peaks]


def loudest_rms_window(
    samples: np.ndarray, sample_rate: int, window_s: float
) -> tuple[int, int]:
    """Enerjisi (karelerin toplami, yani RMS) en yuksek `pencere_sn`
    uzunlugundaki pencerenin [baslangic, bitis) ornek indekslerini doner.

    Parca pencereden kisaysa butun parca doner. Kumulatif toplamla O(n).
    """
    n = len(samples)
    window = round(window_s * sample_rate)
    if window <= 0 or n <= window:
        return 0, n
    squares = np.square(np.asarray(samples, dtype=np.float64))
    cumulative = np.concatenate(([0.0], np.cumsum(squares)))
    energies = cumulative[window:] - cumulative[:-window]
    start = int(np.argmax(energies))
    return start, start + window


def mono_samples(audio: AudioSegment) -> np.ndarray:
    """AudioSegment'i -1..1 araliginda mono float diziye cevirir."""
    raw = np.array(audio.get_array_of_samples(), dtype=np.float64)
    if audio.channels > 1:
        raw = raw.reshape((-1, audio.channels)).mean(axis=1)
    scale = float(1 << (8 * audio.sample_width - 1))
    return raw / scale


class AnalysisService:
    """Masterdan dalga formu ve onizleme uretir."""

    def __init__(self, storage: StorageService | None = None):
        self.storage = storage

    async def analyze(
        self,
        input_key: str,
        preview_key: str,
        peak_count: int,
        preview_seconds: int,
    ) -> dict[str, Any]:
        if not self.storage:
            raise RuntimeError("Storage service not configured")

        ext = os.path.splitext(input_key)[1] or ".wav"
        with tempfile.TemporaryDirectory() as tmpdir:
            input = os.path.join(tmpdir, "input" + ext)
            self.storage.download_key_to_file(input_key, input)
            audio = AudioSegment.from_file(input)

            samples = mono_samples(audio)
            peaks = peak_values(samples, peak_count)
            start, end = loudest_rms_window(samples, audio.frame_rate, preview_seconds)
            bas_ms = int(start * 1000 / audio.frame_rate)
            end_ms = int(end * 1000 / audio.frame_rate)
            preview = audio[bas_ms:end_ms]

            output = os.path.join(tmpdir, "preview.mp3")
            preview.export(output, format="mp3", bitrate=PREVIEW_BIT_RATE)
            preview_url = self.storage.upload_file(preview_key, output, "audio/mpeg")

            return {
                "peaks": peaks,
                "duration": len(audio) / 1000.0,
                "preview_url": preview_url,
            }
