"""Analysis testleri: sentetik ses, ag ve ffmpeg yok."""

import numpy as np
import pytest
from pydantic import ValidationError
from pydub import AudioSegment

import services.analysis as analysis_module
from main import AnalysisRequest
from services.analysis import (
    AnalysisService,
    loudest_rms_window,
    mono_samples,
    peak_values,
)


def test_peak_values_count_and_normalization():
    samples = np.concatenate([np.full(100, 0.25), np.full(100, -0.5)])
    peaks = peak_values(samples, 4)
    assert peaks == [0.5, 0.5, 1.0, 1.0]


def test_peak_values_always_requested_length():
    assert len(peak_values(np.ones(10), 64)) == 64
    assert len(peak_values(np.random.default_rng(1).normal(size=9999), 64)) == 64


def test_peak_values_silent_and_empty():
    assert peak_values(np.zeros(500), 8) == [0.0] * 8
    assert peak_values(np.array([]), 8) == [0.0] * 8
    assert peak_values(np.ones(5), 0) == []


def test_peak_values_in_range():
    peaks = peak_values(np.random.default_rng(2).normal(size=48000), 64)
    assert all(0.0 <= t <= 1.0 for t in peaks)
    assert max(peaks) == 1.0


def test_loudest_rms_window_finds_loud_section():
    rate = 100
    silent = np.full(rate * 40, 0.01)
    noisy = np.full(rate * 30, 0.9)
    samples = np.concatenate([silent, noisy, silent])
    start, end = loudest_rms_window(samples, rate, 30)
    assert (start, end) == (rate * 40, rate * 70)


def test_loudest_rms_window_short_piece_whole():
    assert loudest_rms_window(np.ones(500), 100, 30) == (0, 500)


def test_mono_samples_stereo_average():
    # 16 bit stereo: sol tam, sag sifir -> mono yarim
    left, right = 16384, 0
    data = np.array([left, right] * 4, dtype=np.int16).tobytes()
    audio = AudioSegment(data=data, sample_width=2, frame_rate=8000, channels=2)
    mono = mono_samples(audio)
    assert len(mono) == 4
    assert np.allclose(mono, 0.25)


class FakeStorage:
    def __init__(self):
        self.downloaded = []
        self.uploaded = []

    def download_key_to_file(self, key, path):
        self.downloaded.append(key)

    def upload_file(self, key, path, content_type):
        self.uploaded.append((key, content_type))
        return f"https://makeasinger-private.r2.cloudflarestorage.com/{key}"


def _synthetic_audio(seconds: int, rate: int = 1000) -> AudioSegment:
    # Ilk yarisi sessiz, ikinci yarisi gurultulu kare dalga.
    half = seconds * rate // 2
    waveform = np.concatenate(
        [np.zeros(half), np.tile([20000, -20000], half // 2)]
    ).astype(np.int16)
    return AudioSegment(
        data=waveform.tobytes(), sample_width=2, frame_rate=rate, channels=1
    )


@pytest.mark.asyncio
async def test_analysis_service_preview_and_peaks(monkeypatch):
    audio = _synthetic_audio(80)
    monkeypatch.setattr(analysis_module.AudioSegment, "from_file", lambda path: audio)
    exported = []

    def fake_export(self, path, format=None, bitrate=None):
        exported.append((len(self), format, bitrate))

    monkeypatch.setattr(analysis_module.AudioSegment, "export", fake_export)

    storage = FakeStorage()
    result = await AnalysisService(storage).analyze(
        input_key="social/y1/master.wav",
        preview_key="social/y1/preview.mp3",
        peak_count=64,
        preview_seconds=30,
    )
    assert storage.downloaded == ["social/y1/master.wav"]
    assert storage.uploaded == [("social/y1/preview.mp3", "audio/mpeg")]
    assert len(result["peaks"]) == 64
    assert result["peaks"][0] == 0.0 and result["peaks"][-1] == 1.0
    assert result["duration"] == 80.0
    # 30 sn'lik pencere sessiz olmayan ikinci yaridan secilir.
    assert exported == [(30000, "mp3", "192k")]
    assert result["preview_url"].endswith("social/y1/preview.mp3")


@pytest.mark.asyncio
async def test_analysis_service_short_track_uses_whole(monkeypatch):
    audio = _synthetic_audio(10)
    monkeypatch.setattr(analysis_module.AudioSegment, "from_file", lambda path: audio)
    lengths = []
    monkeypatch.setattr(
        analysis_module.AudioSegment,
        "export",
        lambda self, path, format=None, bitrate=None: lengths.append(len(self)),
    )
    await AnalysisService(FakeStorage()).analyze("k.wav", "p.mp3", 64, 30)
    assert lengths == [10000]


@pytest.mark.asyncio
async def test_analysis_service_without_storage_error():
    with pytest.raises(RuntimeError):
        await AnalysisService(None).analyze("k", "p", 64, 30)


def test_analysis_request_defaults_and_extra_field():
    req = AnalysisRequest(
        input_key="social/y1/master.wav", preview_key="social/y1/preview.mp3"
    )
    assert req.peak_count == 64 and req.preview_seconds == 30
    with pytest.raises(ValidationError):
        AnalysisRequest(input_key="a", preview_key="b", input_url="https://x")


def test_analysis_request_limits():
    with pytest.raises(ValidationError):
        AnalysisRequest(input_key="a", preview_key="b", peak_count=0)
    with pytest.raises(ValidationError):
        AnalysisRequest(input_key="a", preview_key="b", preview_seconds=0)
