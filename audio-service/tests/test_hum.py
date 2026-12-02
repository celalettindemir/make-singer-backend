"""Mirilti hazirlama testleri: sentetik ses, ag yok (ffmpeg gerekir)."""

import shutil
import subprocess
import tracemalloc

import numpy as np
import pytest
from fastapi.testclient import TestClient
from pydub import AudioSegment

import main
from services.hum import HumService, HumUnreadable


class FakeStorage:
    def __init__(self, content: bytes, copy_path=None):
        self.content = content
        self.copy_path = copy_path
        self.uploaded = []
        self.uploaded_file = None

    def download_key_to_file(self, key, path):
        with open(path, "wb") as f:
            f.write(self.content)

    def upload_file(self, key, path, content_type):
        self.uploaded.append((key, content_type))
        shutil.copy(path, self.copy_path)
        self.uploaded_file = self.copy_path
        return key


def _wav_bytes(tmp_path, seconds: int) -> bytes:
    rate = 44100
    t = np.arange(rate * seconds) / rate
    waveform = (np.sin(2 * np.pi * 220 * t) * 10000).astype(np.int16)
    audio = AudioSegment(
        data=waveform.tobytes(), sample_width=2, frame_rate=rate, channels=1
    )
    path = tmp_path / "source.wav"
    audio.export(str(path), format="wav")
    return path.read_bytes()


@pytest.mark.asyncio
async def test_hum_measures_duration_and_writes_mp3(tmp_path):
    fake = FakeStorage(_wav_bytes(tmp_path, 6), str(tmp_path / "cikti.mp3"))
    result = await HumService(fake).prepare("hums/u/p/h-src.wav", "hums/u/p/h.mp3")
    assert abs(result["duration_ms"] - 6000) <= 50
    assert fake.uploaded == [("hums/u/p/h.mp3", "audio/mpeg")]
    assert AudioSegment.from_file(fake.uploaded_file, format="mp3").frame_rate > 0


@pytest.mark.asyncio
async def test_corrupt_file_unreadable():
    fake = FakeStorage(b"bu bir ses degil")
    with pytest.raises(HumUnreadable):
        await HumService(fake).prepare("hums/u/p/h-src.wav", "hums/u/p/h.mp3")
    assert fake.uploaded == []


def test_hum_endpoint_unreadable_422(monkeypatch):
    class Fake:
        async def prepare(self, input_key, output_key):
            raise HumUnreadable("x")

    monkeypatch.setattr(main, "hum_service", Fake())
    client = TestClient(main.app)
    resp = client.post("/hum-prepare", json={"input_key": "a", "output_key": "b"})
    assert resp.status_code == 422


def _long_opus(tmp_path, minute: int) -> bytes:
    """Kucuk ama cozulunce cok buyuk: dusuk bit hizli stereo 48 kHz Opus."""
    path = tmp_path / "uzun.ogg"
    subprocess.run(
        [
            "ffmpeg",
            "-v",
            "error",
            "-f",
            "lavfi",
            "-i",
            "anullsrc=r=48000:cl=stereo",
            "-t",
            str(minute * 60),
            "-c:a",
            "libopus",
            "-b:a",
            "6k",
            str(path),
        ],
        check=True,
    )
    return path.read_bytes()


@pytest.mark.asyncio
async def test_very_long_small_file_is_not_fully_decoded(tmp_path):
    source = _long_opus(tmp_path, 20)
    assert len(source) < 2 * 1024 * 1024  # dosya kucuk, cozulmus hali ~230 MB
    fake = FakeStorage(source, str(tmp_path / "cikti.mp3"))
    tracemalloc.start()
    try:
        result = await HumService(fake).prepare("hums/u/p/h-src.wav", "hums/u/p/h.mp3")
        _, peak = tracemalloc.get_traced_memory()
    finally:
        tracemalloc.stop()
    # Sunucunun 30.5 s ust siniri bunu reddeder; yine de 31 s'de kesilmis olmali.
    assert 30500 < result["duration_ms"] <= 31500
    assert peak < 100 * 1024 * 1024
