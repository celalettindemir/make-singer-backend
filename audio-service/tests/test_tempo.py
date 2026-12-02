"""Tempo olcumu testleri: sentetik vurus izi, ag ve ffmpeg yok."""

import numpy as np
import pytest
from pydantic import ValidationError
from pydub import AudioSegment

import services.tempo as tempo_module
from main import TempoRequest
from services.tempo import TempoService, estimate_tempo

SAMPLE_RATE = 22050


def beat_trace(bpm, seconds=30.0, accented=True):
    """A short noise burst on every beat; stronger at the start of a bar."""
    rng = np.random.default_rng(7)
    samples = np.zeros(int(SAMPLE_RATE * seconds))
    range = 60.0 / bpm
    burst = int(0.02 * SAMPLE_RATE)
    envelope = np.exp(-np.linspace(0, 6, burst))
    for i, t in enumerate(np.arange(0, seconds - 0.05, range)):
        start = int(t * SAMPLE_RATE)
        strength = 1.0 if (accented and i % 4 == 0) else 0.6
        samples[start : start + burst] += strength * envelope * rng.normal(size=burst)
    return samples / np.max(np.abs(samples)) * 0.8


@pytest.mark.parametrize("bpm", [72, 89, 100, 120, 128, 150])
def test_estimate_tempo_finds_beat_trace(bpm):
    assert estimate_tempo(beat_trace(bpm), SAMPLE_RATE) == pytest.approx(bpm, abs=2)


def test_estimate_tempo_silence_none():
    assert estimate_tempo(np.zeros(SAMPLE_RATE * 10), SAMPLE_RATE) is None


def test_estimate_tempo_very_short_piece_none():
    assert estimate_tempo(beat_trace(120, seconds=1.0), SAMPLE_RATE) is None


class FakeStorage:
    def __init__(self):
        self.downloaded = []

    def download_key_to_file(self, key, path):
        self.downloaded.append(key)
        with open(path, "wb") as f:
            f.write(b"ses")


@pytest.mark.asyncio
async def test_tempo_service_measures_by_key(monkeypatch):
    full = np.round(beat_trace(96) * 32767).astype(np.int16)
    audio = AudioSegment(
        full.tobytes(), frame_rate=SAMPLE_RATE, sample_width=2, channels=1
    )
    monkeypatch.setattr(
        tempo_module.AudioSegment, "from_file", staticmethod(lambda _path: audio)
    )
    storage = FakeStorage()

    result = await TempoService(storage).measure("stems/u/p/s.mp3")

    assert storage.downloaded == ["stems/u/p/s.mp3"]
    assert result["bpm"] == pytest.approx(96, abs=2)


@pytest.mark.asyncio
async def test_tempo_service_without_storage_error():
    with pytest.raises(RuntimeError):
        await TempoService(None).measure("stems/u/p/s.mp3")


def test_tempo_request_rejects_extra_field():
    assert TempoRequest(input_key="stems/u/p/s.mp3").input_key == "stems/u/p/s.mp3"
    with pytest.raises(ValidationError):
        TempoRequest(input_key="stems/u/p/s.mp3", input_url="https://x")
