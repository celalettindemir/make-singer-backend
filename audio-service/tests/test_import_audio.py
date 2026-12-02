"""Import measurement tests: fake storage, no network."""

import json

import numpy as np
import pytest
from fastapi.testclient import TestClient
from pydub import AudioSegment

import main
import services.import_audio as import_module
from services.import_audio import ImportAudioService, ImportUnreadable
from tests.test_key import SAMPLE_RATE, chord_sequence
from tests.test_tempo import FakeStorage, beat_trace


def clicking_c_major():
    length = SAMPLE_RATE * 30
    chord = chord_sequence([[60, 64, 67]], seconds=30.0)[:length] * 0.5
    mix = chord + beat_trace(120, seconds=30.0) * 0.5
    return np.round(mix * 32767).astype(np.int16)


def fake_audio(monkeypatch, samples):
    audio = AudioSegment(
        samples.tobytes(), frame_rate=SAMPLE_RATE, sample_width=2, channels=1
    )
    monkeypatch.setattr(
        import_module.AudioSegment, "from_file", staticmethod(lambda _path, **_k: audio)
    )


@pytest.mark.asyncio
async def test_measure_endpoint_returns_bpm_and_key(monkeypatch):
    fake_audio(monkeypatch, clicking_c_major())
    storage = FakeStorage()
    monkeypatch.setattr(main, "import_service", ImportAudioService(storage))

    response = TestClient(main.app).post(
        "/import-measure", json={"input_key": "imports/u/p/source.mp3"}
    )

    assert response.status_code == 200
    body = response.json()
    assert body["bpm"] == pytest.approx(120, abs=3)
    assert body["key"] == {"tonic": "C", "scale": "major"}
    assert storage.downloaded == ["imports/u/p/source.mp3"]


@pytest.mark.asyncio
async def test_undecodable_file_422(monkeypatch):
    def pop(_path):
        raise RuntimeError("bad file")

    monkeypatch.setattr(import_module.AudioSegment, "from_file", staticmethod(pop))
    with pytest.raises(ImportUnreadable):
        await ImportAudioService(FakeStorage()).measure("imports/u/p/x.mp3")

    monkeypatch.setattr(main, "import_service", ImportAudioService(FakeStorage()))
    response = TestClient(main.app).post("/import-measure", json={"input_key": "k.mp3"})
    assert response.status_code == 422


def test_measure_request_rejects_extra_field():
    response = TestClient(main.app).post(
        "/import-measure", json={"input_key": "k.mp3", "input_url": "x"}
    )
    assert response.status_code == 422


class UploaderStorage(FakeStorage):
    def __init__(self):
        super().__init__()
        self.uploaded = {}

    def upload_file(self, key, path, content_type):
        with open(path, "rb") as f:
            self.uploaded[key] = (f.read(), content_type)
        return f"https://r2.test/{key}"


def sine(hz, seconds, rate=SAMPLE_RATE, magnitude=0.5):
    t = np.arange(int(rate * seconds)) / rate
    return magnitude * np.sin(2 * np.pi * hz * t)


def integer(samples):
    return np.round(np.clip(samples, -1, 1) * 32767).astype(np.int16)


@pytest.mark.asyncio
async def test_prepare_measures_whole_duration(monkeypatch):
    fake_audio(monkeypatch, integer(sine(220, 45)))
    storage = FakeStorage()
    monkeypatch.setattr(main, "import_service", ImportAudioService(storage))

    response = TestClient(main.app).post(
        "/import-prepare", json={"input_key": "imports/u/p/source.mp3"}
    )

    assert response.status_code == 200
    assert response.json()["duration_ms"] == pytest.approx(45000, abs=50)
    assert storage.downloaded == ["imports/u/p/source.mp3"]


@pytest.mark.asyncio
async def test_prepare_corrupt_file_422(monkeypatch):
    def pop(_path, **_k):
        raise RuntimeError("bad file")

    monkeypatch.setattr(import_module.AudioSegment, "from_file", staticmethod(pop))
    with pytest.raises(ImportUnreadable):
        await ImportAudioService(FakeStorage()).prepare("imports/u/p/x.mp3")

    monkeypatch.setattr(main, "import_service", ImportAudioService(FakeStorage()))
    response = TestClient(main.app).post("/import-prepare", json={"input_key": "k.mp3"})
    assert response.status_code == 422
    assert response.json()["detail"] == "undecodable"


def vocal(hz):
    return np.concatenate(
        [
            np.zeros(SAMPLE_RATE // 2),
            sine(hz, 0.6),
            np.zeros(SAMPLE_RATE // 2),
            sine(hz * 2 ** (2 / 12), 0.8),
            np.zeros(SAMPLE_RATE // 2),
        ]
    )


def word(text, start, end):
    return {"word": text, "start_s": start, "end_s": end, "success": True}


async def generate_notes(monkeypatch, hz, sections, words):
    fake_audio(monkeypatch, integer(vocal(hz)))
    storage = UploaderStorage()
    result = await ImportAudioService(storage).notes(
        "imports/u/p/vokal.mp3", words, sections, 100.0, "imports/u/p/notes.json"
    )
    return result, storage


@pytest.mark.asyncio
async def test_notes_shift_zero_and_version_1(monkeypatch):
    sections = [{"id": "v1", "lines": ["la la", "si si"]}]
    words = [
        word("la", 0.5, 1.0),
        word("la", 1.0, 1.1),
        word("si", 1.6, 2.0),
        word("si", 2.0, 2.4),
    ]
    result, storage = await generate_notes(monkeypatch, 220, sections, words)

    assert result["notes_url"] == "https://r2.test/imports/u/p/notes.json"
    doc = json.loads(storage.uploaded["imports/u/p/notes.json"][0])
    assert storage.uploaded["imports/u/p/notes.json"][1] == "application/json"
    assert doc["version"] == 1
    assert doc["offsetMs"] == 0
    assert doc["pitchShiftSemitones"] == 0
    assert len(doc["lines"]) == 2
    assert doc["lines"][0]["sectionId"] == "v1"
    assert result["range_midi"] is not None
    assert result["lines_matched"] >= 1


@pytest.mark.asyncio
async def test_female_range_picked(monkeypatch):
    sections = [{"id": "v1", "lines": ["la la"]}]
    words = [word("la", 0.5, 1.1), word("la", 1.6, 2.4)]
    _result, storage = await generate_notes(monkeypatch, 440, sections, words)

    doc = json.loads(storage.uploaded["imports/u/p/notes.json"][0])
    midis = [
        n["midi"]
        for line in doc["lines"]
        for s in line["syllables"]
        for n in s["notes"]
    ]
    assert any(abs(m - 69) <= 1 for m in midis)


class RealFileStorage:
    """Depo sahtesi: indirilen dosyaya gercek bir wav yazar."""

    def __init__(self, audio):
        self.audio = audio

    def download_key_to_file(self, key, path):
        self.audio.export(path, format="wav")


@pytest.mark.asyncio
async def test_prepare_long_file_cut_at_limit():
    # 500 s sessizlik, 8 kHz mono: sinirin (482 s) uzerinde.
    long = AudioSegment.silent(duration=500_000, frame_rate=8000).set_channels(1)

    result = await ImportAudioService(RealFileStorage(long)).prepare(
        "imports/u/p/uzun.wav"
    )

    # Core 480 500 ms ustunu reddeder; kesik okuma yine de bu esigi asar.
    assert 480_500 < result["duration_ms"] <= 482_000
