"""Ayirma servisi testleri: sahte model, ag yok, torch/demucs yuklenmez.

`heavy` isaretli test gercek htdemucs modelini kullanir ve varsayilan kosuda
atlanir (imajda calistirilir).
"""

import asyncio
import threading
import time

import numpy as np
import pytest
from fastapi.testclient import TestClient
from pydub import AudioSegment

import separation_main
from services.separation import (
    SeparationService,
    separate_waveform,
)

SR = 44100


class FakeModel:
    samplerate = 44100
    audio_channels = 2
    sources = ("drums", "bass", "other", "vocals")


def fake_apply(model, input, **kwargs):
    """Girdiyi dort esit parcaya boler: (1, C, N) -> (1, 4, C, N)."""
    return np.repeat(input[:, None, :, :] / 4.0, 4, axis=1)


class FakeStorage:
    def __init__(self, content: bytes = b""):
        self.content = content
        self.uploaded = {}

    def download_key_to_file(self, key, path):
        with open(path, "wb") as f:
            f.write(self.content)

    def upload_file(self, key, path, content_type):
        with open(path, "rb") as f:
            self.uploaded[key] = (content_type, f.read())
        return key


def _sine_wav(tmp_path, seconds: float) -> bytes:
    t = np.arange(int(SR * seconds)) / SR
    waveform = (np.sin(2 * np.pi * 220 * t) * 10000).astype(np.int16)
    audio = AudioSegment(
        data=waveform.tobytes(), sample_width=2, frame_rate=SR, channels=1
    )
    path = tmp_path / "kaynak.wav"
    audio.export(str(path), format="wav")
    return path.read_bytes()


def _service(storage, apply_fn=fake_apply):
    return SeparationService(storage, load_model=FakeModel, apply_fn=apply_fn)


def test_mono_input_converted_to_stereo():
    waveform = np.random.default_rng(0).standard_normal((1, 4000)).astype(np.float32)
    result = separate_waveform(waveform, FakeModel(), apply_fn=fake_apply)
    for stem in result.values():
        assert stem.shape == (2, 4000)


def test_normalization_is_reverted():
    # Zero-mean input like real audio: demucs adds the removed mean back to every
    # stem, so only a (near) zero mean keeps the stems summing to the input.
    waveform = (
        np.random.default_rng(1).standard_normal((2, 4000)).astype(np.float32) * 0.1
    )
    waveform -= waveform.mean()
    result = separate_waveform(waveform, FakeModel(), apply_fn=fake_apply)
    total = sum(result.values())
    assert np.allclose(total, waveform, atol=1e-4)


def test_stem_name_mapping():
    waveform = np.zeros((2, 100), dtype=np.float32)
    result = separate_waveform(waveform, FakeModel(), apply_fn=fake_apply)
    assert set(result) == {"vocal", "drums", "bass", "rest"}


def test_separate_endpoint_writes_keys_under_prefix(tmp_path):
    fake = FakeStorage(_sine_wav(tmp_path, 3))
    separation_main.separation_service = _service(fake)
    client = TestClient(separation_main.app)
    response = client.post(
        "/separate",
        json={"input_key": "imports/u/j/source.wav", "output_prefix": "imports/u/j/"},
    )
    assert response.status_code == 200
    body = response.json()
    assert abs(body["duration_ms"] - 3000) <= 50
    assert [s["instrument"] for s in body["stems"]] == [
        "vocal",
        "drums",
        "bass",
        "rest",
    ]
    assert [s["key"] for s in body["stems"]] == [
        "imports/u/j/vocal.mp3",
        "imports/u/j/drums.mp3",
        "imports/u/j/bass.mp3",
        "imports/u/j/rest.mp3",
    ]
    assert set(fake.uploaded) == {s["key"] for s in body["stems"]}
    kind, data = fake.uploaded["imports/u/j/vocal.mp3"]
    assert kind == "audio/mpeg"
    path = tmp_path / "vocal.mp3"
    path.write_bytes(data)
    mp3 = AudioSegment.from_file(str(path), format="mp3")
    assert (mp3.frame_rate, mp3.channels) == (44100, 2)


def test_separate_endpoint_rejects_extra_field():
    separation_main.separation_service = _service(FakeStorage())
    response = TestClient(separation_main.app).post(
        "/separate", json={"input_key": "a", "output_prefix": "b/", "x": 1}
    )
    assert response.status_code == 422


def test_missing_service_503():
    separation_main.separation_service = None
    response = TestClient(separation_main.app).post(
        "/separate", json={"input_key": "a", "output_prefix": "b/"}
    )
    assert response.status_code == 503


def test_corrupt_file_422():
    fake = FakeStorage(b"bu bir ses degil")
    separation_main.separation_service = _service(fake)
    response = TestClient(separation_main.app).post(
        "/separate", json={"input_key": "imports/u/j/source.mp3", "output_prefix": "p/"}
    )
    assert response.status_code == 422
    assert response.json()["detail"] == "undecodable"
    assert fake.uploaded == {}


@pytest.mark.asyncio
async def test_single_job_at_a_time(tmp_path):
    inside = 0
    most = 0
    lock = threading.Lock()

    def counting_apply(model, input, **kwargs):
        nonlocal inside, most
        with lock:
            inside += 1
            most = max(most, inside)
        time.sleep(0.2)
        with lock:
            inside -= 1
        return fake_apply(model, input, **kwargs)

    fake = FakeStorage(_sine_wav(tmp_path, 1))
    service = _service(fake, apply_fn=counting_apply)
    await asyncio.gather(
        service.separate("imports/u/a/source.wav", "imports/u/a/"),
        service.separate("imports/u/b/source.wav", "imports/u/b/"),
    )
    assert most == 1


@pytest.mark.heavy
def test_real_model_separates_vocal(tmp_path):
    rng = np.random.default_rng(0)
    n = SR * 10
    t = np.arange(n) / SR
    audio = 0.3 * np.sin(2 * np.pi * (220 + 5 * np.sin(2 * np.pi * 5 * t)) * t)
    for beat in np.arange(0, 10, 0.5):
        i = int(beat * SR)
        audio[i : i + 2000] += (
            rng.standard_normal(2000) * 0.5 * np.exp(-np.arange(2000) / 400)
        )
    audio += rng.standard_normal(n) * 0.01
    pcm = (np.clip(audio, -1, 1) * 32767).astype(np.int16)
    path = tmp_path / "ornek.wav"
    AudioSegment(data=pcm.tobytes(), sample_width=2, frame_rate=SR, channels=1).export(
        str(path), format="wav"
    )

    fake = FakeStorage(path.read_bytes())
    service = SeparationService(fake)  # varsayilan: gercek htdemucs
    result = asyncio.run(service.separate("imports/u/j/source.wav", "imports/u/j/"))

    assert abs(result["duration_ms"] - 10000) <= 50
    assert [s["instrument"] for s in result["stems"]] == [
        "vocal",
        "drums",
        "bass",
        "rest",
    ]
    energies = {}
    for s in result["stems"]:
        mp3_path = tmp_path / (s["instrument"] + ".mp3")
        mp3_path.write_bytes(fake.uploaded[s["key"]][1])
        piece = AudioSegment.from_file(str(mp3_path), format="mp3")
        assert abs(len(piece) - 10000) <= 100
        energies[s["instrument"]] = piece.rms
    assert max(energies.values()) > 0
    assert len(set(energies.values())) > 1
