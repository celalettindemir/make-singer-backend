"""Mastering zinciri testleri: sentetik ses, ag ve ffmpeg yok."""

import re
import time

import numpy as np
from pydub import AudioSegment

from services.master import PROFILES, MasterService, _to_float

SAMPLE_RATE = 48000


def sine(frequency, seconds=1.0, magnitude=1.0, channel=2):
    """Verilen genlikte (0-1) 16 bit sinus; genlik 1.0 tam olcek demek."""
    t = np.arange(int(SAMPLE_RATE * seconds)) / SAMPLE_RATE
    waveform = magnitude * np.sin(2 * np.pi * frequency * t)
    full = np.round(waveform * 32767).astype(np.int16)
    mixed = np.repeat(full[:, None], channel, axis=1).reshape(-1)
    return AudioSegment(
        mixed.tobytes(), frame_rate=SAMPLE_RATE, sample_width=2, channels=channel
    )


def samples(audio):
    array = np.array(audio.get_array_of_samples(), dtype=np.float64)
    return array / float(2 ** (8 * audio.sample_width - 1))


def frequency_magnitude(audio, frequency):
    """Sol kanalda tek bir frekansin genligi (DFT izdusumu)."""
    left = samples(audio)[:: audio.channels]
    t = np.arange(len(left)) / audio.frame_rate
    return 2 * abs(np.mean(left * np.exp(-2j * np.pi * frequency * t)))


def test_full_scale_stems_do_not_clip_when_summed():
    """Iki tam olcek stem ust uste binince tepe kirpilmamali, sekil korunmali."""
    a = sine(440, magnitude=0.9)
    b = sine(440, magnitude=0.9)

    mix = MasterService()._mix_stems([a, b], [{}, {}])

    s = samples(mix)
    clipped = np.sum(np.abs(s) >= 0.999)
    assert clipped == 0
    # Kirpilmis sinus kare dalgaya doner; temiz toplam 3. harmonik tasimaz.
    assert frequency_magnitude(mix, 1320) < 0.01 * frequency_magnitude(mix, 440)


def test_adding_vocal_does_not_clip():
    music = sine(220, magnitude=0.9)
    vocal = sine(220, magnitude=0.9, channel=1)

    total = MasterService._sum([music, vocal])

    assert np.sum(np.abs(samples(total)) >= 0.999) == 0
    assert total.channels == 2
    assert len(total) == len(music)


def test_sum_pads_short_piece_to_long():
    long = sine(220, seconds=1.0, magnitude=0.2)
    short = sine(220, seconds=0.5, magnitude=0.2)

    assert len(MasterService._sum([long, short])) == len(long)


def test_warm_keeps_frequency_balance():
    """Eski EQ sesi 200 Hz alt geciren ve 8 kHz ust geciren suzgeclerden
    art arda geciriyordu; normalize bunu tek tonda gizler, karisimda gizleyemez."""
    input = sine(60, magnitude=0.3).overlay(sine(1000, magnitude=0.3))

    output = MasterService()._apply_mastering(input, PROFILES["warm"])

    ratio = frequency_magnitude(output, 1000) / frequency_magnitude(output, 60)
    # warm basi +2 dB, ortayi duz birakir: oran 1'in biraz altinda kalmali.
    assert 0.5 < ratio < 1.0


def test_warm_boosts_bass_relative_to_mid():
    bass = sine(60, magnitude=0.3)
    mid = sine(1000, magnitude=0.3)
    service = MasterService()
    eq = {"eq": PROFILES["warm"]["eq"]}

    bass_gain = frequency_magnitude(service._apply_eq(bass, eq), 60) / 0.3
    mid_gain = frequency_magnitude(service._apply_eq(mid, eq), 1000) / 0.3

    assert bass_gain > mid_gain * 1.15


def test_loud_boosts_treble_relative_to_mid():
    treble = sine(12000, magnitude=0.3)
    mid = sine(1000, magnitude=0.3)
    service = MasterService()
    eq = {"eq": PROFILES["loud"]["eq"]}

    treble_gain = frequency_magnitude(service._apply_eq(treble, eq), 12000) / 0.3
    mid_gain = frequency_magnitude(service._apply_eq(mid, eq), 1000) / 0.3

    # Tek kutuplu shelf 12 kHz'de nominal +2 dB'nin ~+1 dB'ini verir.
    assert treble_gain > mid_gain * 1.1


def test_flat_eq_leaves_audio_unchanged():
    input = sine(1000, magnitude=0.3)

    output = MasterService()._apply_eq(input, {"eq": PROFILES["clean"]["eq"]})

    assert np.allclose(samples(output), samples(input), atol=1e-4)


def _place(vocal, **fields):
    return MasterService._place_take(vocal, fields)


def test_vocal_starts_with_silence_for_start_ms():
    vocal = sine(440, seconds=1.0, magnitude=0.5)

    builtin = _place(vocal, start_ms=1000)

    assert len(builtin) == 2000
    s = samples(builtin)
    assert np.max(np.abs(s[: SAMPLE_RATE * builtin.channels])) == 0
    assert np.max(np.abs(s[SAMPLE_RATE * builtin.channels :])) > 0.4
    assert builtin.channels == vocal.channels
    assert builtin.frame_rate == vocal.frame_rate


def test_vocal_cut_at_end_ms_and_fades_out():
    vocal = sine(440, seconds=2.0, magnitude=0.5)

    builtin = _place(vocal, start_ms=500, end_ms=1500)

    assert len(builtin) == 1500  # 500 sessizlik + 1000 kesilmis vokal
    s = samples(builtin)[:: builtin.channels]
    assert np.max(np.abs(s[-10:])) < 0.05  # fade-out kesimde sifira iner
    assert np.max(np.abs(s[-SAMPLE_RATE // 10 : -SAMPLE_RATE // 20])) > 0.4


def test_vocal_end_ms_beyond_vocal_length_leaves_it():
    vocal = sine(440, seconds=1.0, magnitude=0.5)

    builtin = _place(vocal, end_ms=5000)

    assert len(builtin) == 1000
    assert samples(builtin).tolist() == samples(vocal).tolist()


def test_missing_field_keeps_old_behavior():
    vocal = sine(440, seconds=1.0, magnitude=0.5)

    builtin = _place(vocal, key="x", volume=1.0, start_ms=None, end_ms=None)

    assert builtin.raw_data == vocal.raw_data


def test_vocals_in_different_sections_do_not_overlap():
    a = sine(440, seconds=1.0, magnitude=0.5)
    b = sine(660, seconds=1.0, magnitude=0.5)

    total = MasterService._sum(
        [_place(a, start_ms=0, end_ms=1000), _place(b, start_ms=1000)]
    )

    assert len(total) == 2000
    first = total[:1000]
    second = total[1000:]
    assert frequency_magnitude(first, 440) > 0.3
    assert frequency_magnitude(first, 660) < 0.01
    assert frequency_magnitude(second, 660) > 0.3
    assert frequency_magnitude(second, 440) < 0.01


def test_pydantic_end_start_validation():
    import pytest
    from pydantic import ValidationError

    from main import VocalTakeInput

    assert VocalTakeInput(key="k", start_ms=0, end_ms=10).end_ms == 10
    assert VocalTakeInput(key="k").start_ms is None
    with pytest.raises(ValidationError):
        VocalTakeInput(key="k", start_ms=100, end_ms=100)
    with pytest.raises(ValidationError):
        VocalTakeInput(key="k", start_ms=-1)


class _FakeStorage:
    """download_key_to_file yerine hazir bir sesi diske yazar."""

    def __init__(self, audio):
        self.audio = audio

    def download_key_to_file(self, key, path):
        self.audio.export(path, format="wav")


def _peak(audio):
    return np.max(np.abs(samples(audio)))


def test_take_gain_applied(tmp_path):
    import pytest

    vocal = sine(440, seconds=1.0, magnitude=0.5)
    service = MasterService()
    service.storage = _FakeStorage(vocal)

    zero = service._load_vocals(str(tmp_path), [{"key": "k"}])
    muted = service._load_vocals(str(tmp_path), [{"key": "k", "gain_db": -6.0}])

    diff_db = 20 * np.log10(_peak(muted) / _peak(zero))
    assert diff_db == pytest.approx(-6.0, abs=0.5)


def test_pydantic_gain_db_limits():
    import pytest
    from pydantic import ValidationError

    from main import VocalTakeInput

    assert VocalTakeInput(key="k").gain_db is None
    assert VocalTakeInput(key="k", gain_db=-6).gain_db == -6
    with pytest.raises(ValidationError):
        VocalTakeInput(key="k", gain_db=13)
    with pytest.raises(ValidationError):
        VocalTakeInput(key="k", gain_db=-61)


def test_master_does_not_block_event_loop():
    # Master suresince /health cevap vermezse kubelet servisi oldurur ve
    # hemen ardindan gelen /encode istekleri "connection refused" alir.
    import asyncio

    service = MasterService()
    service.storage = object()

    def heavy_chain(*_):
        time.sleep(1.0)  # CPU ve R2 G/C gibi engelleyici
        return {"output_url": "https://depo/m.wav"}

    service._process = heavy_chain

    async def scenario():
        clicks = 0
        done = False

        async def hour():
            nonlocal clicks
            while not done:
                await asyncio.sleep(0.02)
                clicks += 1

        task = asyncio.create_task(hour())
        result = await service.process(
            stem_keys=["a"],
            mix_settings=[],
            profile="clean",
            vocal_takes=[],
            output_key="m.wav",
        )
        done = True
        await task
        return result, clicks

    result, clicks = asyncio.run(scenario())
    assert result["output_url"] == "https://depo/m.wav"
    # 1 s engelleyici is boyunca saat donmeye devam etmeli.
    assert clicks >= 20


# --- C vocal chain in the final master -------------------------------------

import logging
import shutil

import pytest

from services import master as master_module
from services import vocal_chain


class FakeStorage:
    """Anahtarlari tmp_path altindaki WAV dosyalarina esler."""

    def __init__(self, tmp_path):
        self.root = tmp_path / "depo"
        self.root.mkdir()
        self.uploaded = {}

    def add(self, key, audio):
        path = self.root / key.replace("/", "_")
        audio.export(str(path), format="wav")
        self.__dict__.setdefault("harita", {})[key] = path

    def download_key_to_file(self, key, path):
        map = self.__dict__.get("harita", {})
        if key not in map:
            raise FileNotFoundError(key)
        shutil.copy(map[key], path)

    def upload_file(self, key, path, content_type):
        copy = self.root / ("yuklenen_" + key.replace("/", "_"))
        shutil.copy(path, copy)
        self.uploaded[key] = str(copy)
        return path


def array_audio(x, rate, channel=1):
    """float (N,) -> 16 bit AudioSegment."""
    full = np.round(np.clip(x, -1, 1) * 32767).astype(np.int16)
    mixed = np.repeat(full[:, None], channel, axis=1).reshape(-1)
    return AudioSegment(
        mixed.tobytes(), frame_rate=rate, sample_width=2, channels=channel
    )


def pink_noise(seconds, rate=44100, seed=1):
    rng = np.random.default_rng(seed)
    n = int(seconds * rate)
    spec = np.fft.rfft(rng.standard_normal(n))
    f = np.maximum(np.arange(len(spec)), 1)
    x = np.fft.irfft(spec / np.sqrt(f), n)
    return x / np.max(np.abs(x))


def song_stem(seconds=20, rate=44100):
    t = np.arange(int(seconds * rate)) / rate
    x = 0.25 * pink_noise(seconds, rate) + 0.25 * np.sin(2 * np.pi * 110 * t)
    return array_audio(x, rate, channel=2)


def song_like_vocal(seconds, rate=44100, seed=3):
    """Duzensiz araliklarla gelen harmonikli notalar: belirgin vurus zarfi."""
    rng = np.random.default_rng(seed)
    n = int(seconds * rate)
    x = np.zeros(n)
    t0 = 0.2
    while t0 < seconds - 0.5:
        long = rng.uniform(0.15, 0.5)
        f0 = 220.0
        i0, i1 = int(t0 * rate), int((t0 + long) * rate)
        t = np.arange(i1 - i0) / rate
        note = sum(np.sin(2 * np.pi * f0 * k * t) / k for k in range(1, 8))
        envelope = np.minimum(1, t / 0.01) * np.exp(-3 * t)
        x[i0:i1] += 0.3 * note * envelope
        t0 += long + rng.uniform(0.1, 0.5)
    return x


def build_service(tmp_path, stem=None, **to_add):
    storage = FakeStorage(tmp_path)
    storage.add("stems/a.wav", stem if stem is not None else song_stem())
    for key, audio in to_add.items():
        storage.add(key.replace("__", "/"), audio)
    return MasterService(storage), storage


def run_master(
    service,
    takes=(),
    profile="clean",
    guide_key=None,
    sure_stem=None,
    vocal_balance_db=0.0,
):
    return service._process(
        ["stems/a.wav"],
        [{}],
        profile,
        list(takes),
        "out/master.wav",
        guide_key,
        vocal_balance_db,
    )


def read(storage):
    return AudioSegment.from_file(storage.uploaded["out/master.wav"])


@pytest.mark.parametrize("profile", ["clean", "warm", "loud"])
def test_every_profile_lufs_on_target_peak_at_threshold(tmp_path, profile):
    service, storage = build_service(tmp_path)

    result = run_master(service, profile=profile)

    setting = PROFILES[profile]
    assert result["lufs"] == pytest.approx(setting["target_lufs"], abs=0.5)
    output = read(storage)
    assert output.frame_rate == 48000
    peak_db = 20 * np.log10(np.max(np.abs(samples(output))))
    assert peak_db <= setting["limiter_threshold"] + 0.01
    assert result["peak_db"] <= setting["limiter_threshold"] + 0.01


def test_no_user_take_chain_does_not_run(tmp_path, monkeypatch):
    def boom(*_a, **_k):
        raise AssertionError("zincir calismamali")

    monkeypatch.setattr(vocal_chain, "process_vocal", boom)
    service, _ = build_service(
        tmp_path, guides__app=array_audio(song_like_vocal(5), 44100)
    )

    result = run_master(service, [{"key": "guides/app"}])

    assert result["duration"] > 0


def test_ai_take_skips_chain(tmp_path, monkeypatch):
    calls = []
    real = vocal_chain.process_vocal

    def spy(voc, rate, ref):
        calls.append(np.asarray(voc).copy())
        return real(voc, rate, ref)

    monkeypatch.setattr(vocal_chain, "process_vocal", spy)
    application = np.zeros(44100 * 6)
    application[44100 * 4 :] = 0.5 * np.sin(
        2 * np.pi * 330 * np.arange(44100 * 2) / 44100
    )
    service, _ = build_service(
        tmp_path,
        guides__app=array_audio(application, 44100),
        vocals__user=array_audio(song_like_vocal(4), 44100),
    )

    run_master(service, [{"key": "guides/app"}, {"key": "vocals/user"}])

    assert len(calls) == 1
    # Uygulama vokali (330 Hz, 4 s sonrasi) zincire giren izde olmamali.
    trace = calls[0]
    n4 = 44100 * 4
    assert len(trace) > n4 + 4410
    assert np.max(np.abs(trace[n4 + 4410 :])) < 1e-6


def test_no_guide_builtin_curve_and_shift_zero(tmp_path, caplog):
    service, _ = build_service(
        tmp_path, vocals__user=array_audio(song_like_vocal(4), 44100)
    )

    with caplog.at_level(logging.INFO, logger="uvicorn.error"):
        run_master(service, [{"key": "vocals/user"}])

    text = caplog.text
    assert "vocal chain: ref=builtin-" in text
    assert "shift_ms=0" in text
    assert "vocal chain: vocal_lufs=" in text


def test_guide_download_failure_uses_builtin_curve(tmp_path, caplog):
    service, _ = build_service(
        tmp_path, vocals__user=array_audio(song_like_vocal(4), 44100)
    )

    with caplog.at_level(logging.INFO, logger="uvicorn.error"):
        result = run_master(
            service, [{"key": "vocals/user"}], guide_key="guides/missing"
        )

    assert result["duration"] > 0
    assert "ref=builtin-" in caplog.text
    assert "guide guides/missing unusable" in caplog.text


def test_shift_applied_with_guide(tmp_path, caplog, monkeypatch):
    guide = song_like_vocal(12)
    start_ms = 2000
    piece = guide[88200 : 88200 + 44100 * 5]
    delayed = np.concatenate([np.zeros(int(0.340 * 44100)), piece])
    ltas = vocal_chain.ltas_db(guide, 44100)
    monkeypatch.setattr(master_module, "choose_reference", lambda *_a: ("guide", ltas))
    service, _ = build_service(
        tmp_path,
        guides__guide=array_audio(guide, 44100),
        vocals__user=array_audio(delayed, 44100),
    )

    with caplog.at_level(logging.INFO, logger="uvicorn.error"):
        run_master(
            service,
            [{"key": "vocals/user", "start_ms": start_ms}],
            guide_key="guides/guide",
        )

    found = re.search(r"shift_ms=(-?\d+)", caplog.text)
    assert found, caplog.text
    assert int(found.group(1)) == pytest.approx(-340, abs=20)


def test_take_past_song_end_is_not_clipped(tmp_path):
    service, _ = build_service(
        tmp_path,
        stem=song_stem(10),
        vocals__user=array_audio(song_like_vocal(3), 44100),
    )

    result = run_master(service, [{"key": "vocals/user", "start_ms": 9000}])

    assert result["duration"] == pytest.approx(12.0, abs=0.05)


def test_different_sample_rates_same_timeline(tmp_path):
    silent = array_audio(np.zeros(22050 * 4), 22050, channel=2)
    note = 0.5 * np.sin(2 * np.pi * 440 * np.arange(48000 * 2) / 48000)
    service, storage = build_service(
        tmp_path, stem=silent, vocals__user=array_audio(note, 48000)
    )

    run_master(service, [{"key": "vocals/user", "start_ms": 1000}])

    audio = samples(read(storage))[::2]
    threshold = 0.05 * np.max(np.abs(audio))
    first = np.argmax(np.abs(audio) > threshold) / 48000
    assert first == pytest.approx(1.0, abs=0.01)


@pytest.mark.parametrize("threshold,ratio", [(-20, 2.0), (-15, 4.0)])
def test_compressor_matches_pydub(threshold, ratio):
    """Bellek dostu kompresor, pydub'un kare kare dongusuyle ayni sesi uretir."""
    from pydub.effects import compress_dynamic_range as pydub_compressor

    from services.master import compress_dynamic_range

    envelope = np.concatenate(
        [np.full(9000, 0.05), np.full(12000, 0.8), np.full(9000, 0.1)]
    )
    t = np.arange(len(envelope)) / SAMPLE_RATE
    waveform = envelope * np.sin(2 * np.pi * 300 * t)
    audio = AudioSegment(
        np.round(np.repeat(waveform, 2) * 32767).astype("<i2").tobytes(),
        frame_rate=SAMPLE_RATE,
        sample_width=2,
        channels=2,
    )

    expected = np.array(
        pydub_compressor(audio, threshold, ratio).get_array_of_samples(), dtype=np.int64
    )
    result = np.array(
        compress_dynamic_range(audio, threshold, ratio).get_array_of_samples(),
        dtype=np.int64,
    )

    assert len(result) == len(expected)
    assert np.abs(result - expected).max() <= 2


def _full_scale_stem(seconds=8, rate=44100):
    t = np.arange(int(seconds * rate)) / rate
    x = 0.5 * pink_noise(seconds, rate) + 0.5 * np.sin(2 * np.pi * 110 * t)
    return array_audio(x / np.max(np.abs(x)), rate, channel=2)


def test_full_scale_instrumental_and_take_do_not_clip_in_chain(tmp_path):
    service, _ = build_service(
        tmp_path, vocals__user=array_audio(song_like_vocal(6), 44100)
    )
    stem = _full_scale_stem()
    take = {"key": "vocals/user", "start_ms": 500}

    chained, _ = service._apply_vocal_chain(str(tmp_path), [stem], [take], None)

    x = _to_float(chained)
    full = np.sum(np.abs(x) >= 0.999)
    assert full == 0
    assert np.max(np.abs(x)) <= master_module.HEADROOM_PEAK + 1e-3


def _format(path):
    import wave

    with wave.open(path, "rb") as w:
        return w.getsampwidth(), w.getframerate(), w.getnchannels()


def test_output_16_bit_48_khz_stereo_without_take(tmp_path):
    service, storage = build_service(tmp_path)
    service._process(["stems/a.wav"], [{}], "warm", [], "out/master.wav", None)
    assert _format(storage.uploaded["out/master.wav"]) == (2, 48000, 2)


def test_output_16_bit_48_khz_stereo_with_take(tmp_path):
    service, storage = build_service(
        tmp_path, vocals__user=array_audio(song_like_vocal(4), 44100)
    )
    run_master(service, [{"key": "vocals/user"}], profile="loud")
    assert _format(storage.uploaded["out/master.wav"]) == (2, 48000, 2)


def test_48_khz_stem_15_khz_tone_survives_user_take_path(tmp_path):
    rate = 48000
    t = np.arange(rate * 6) / rate
    tone = 0.03 * np.sin(2 * np.pi * 15000 * t)
    stem = array_audio(tone, rate, channel=2)
    # Take is 1 s long at 4.5 s, so 1 s to 4 s is instrumental only.
    service, _ = build_service(
        tmp_path, stem=stem, vocals__user=array_audio(song_like_vocal(1), 44100)
    )
    take = {"key": "vocals/user", "start_ms": 4500}

    result, _ = service._apply_vocal_chain(str(tmp_path), [stem], [take], None)

    assert result.frame_rate == 44100
    x = _to_float(result)[:, 0][44100 : 44100 * 4]
    spec = np.abs(np.fft.rfft(x * np.hanning(len(x))))
    f = np.fft.rfftfreq(len(x), 1 / 44100)
    peak = spec[np.abs(f - 15000) < 20].max()
    expected = 0.03 * np.sum(np.hanning(len(x))) / 2
    assert 20 * np.log10(peak / expected) == pytest.approx(0, abs=0.5)
    fake = spec[np.abs(f - 15000) > 300].max()
    assert 20 * np.log10(fake / peak) < -60


def test_compressor_matches_pydub_voiced_start_32_bit():
    from pydub.effects import compress_dynamic_range as pydub_compressor

    from services.master import compress_dynamic_range

    n = 12000
    t = np.arange(n) / SAMPLE_RATE
    envelope = np.where(t < 0.12, 0.9, 0.05)  # loud from the very first frame
    waveform = envelope * np.sin(2 * np.pi * 300 * t)
    audio = AudioSegment(
        np.round(np.repeat(waveform, 2) * (2**31 - 1)).astype("<i4").tobytes(),
        frame_rate=SAMPLE_RATE,
        sample_width=4,
        channels=2,
    )

    expected = np.array(
        pydub_compressor(audio, -20, 4.0).get_array_of_samples(), dtype=np.int64
    )
    result = np.array(
        compress_dynamic_range(audio, -20, 4.0).get_array_of_samples(), dtype=np.int64
    )

    assert len(result) == len(expected)
    assert np.abs(result - expected).max() <= 64  # int32 LSB, incl. the first 10 ms


def test_two_concurrent_masters_wait_for_each_other():
    import asyncio
    import threading

    service = MasterService()
    service.storage = object()
    concurrent = 0
    most = 0
    lock = threading.Lock()

    def chain(*_):
        nonlocal concurrent, most
        with lock:
            concurrent += 1
            most = max(most, concurrent)
        time.sleep(0.2)
        with lock:
            concurrent -= 1
        return {"output_url": "u"}

    service._process = chain

    async def scenario():
        request = {
            "stem_keys": ["a"],
            "mix_settings": [],
            "profile": "clean",
            "vocal_takes": [],
            "output_key": "m.wav",
        }
        await asyncio.gather(service.process(**request), service.process(**request))

    asyncio.run(scenario())
    assert most == 1


def test_balance_written_to_master_log(tmp_path, caplog):
    service, _ = build_service(
        tmp_path, vocals__user=array_audio(song_like_vocal(4), 44100)
    )
    with caplog.at_level(logging.INFO, logger="uvicorn.error"):
        run_master(service, [{"key": "vocals/user"}], vocal_balance_db=3.0)
    assert "balance_db=3.0" in caplog.text


def test_balance_boost_does_not_clip_and_stays_on_target(tmp_path):
    service, storage = build_service(
        tmp_path,
        stem=_full_scale_stem(),
        vocals__user=array_audio(song_like_vocal(6) / 0.3, 44100),
    )
    result = run_master(
        service, [{"key": "vocals/user"}], profile="loud", vocal_balance_db=6.0
    )
    setting = PROFILES["loud"]
    assert result["lufs"] == pytest.approx(setting["target_lufs"], abs=0.5)
    assert result["peak_db"] <= setting["limiter_threshold"] + 0.01
    peak_db = 20 * np.log10(np.max(np.abs(samples(read(storage)))))
    assert peak_db <= setting["limiter_threshold"] + 0.01


def test_balance_not_applied_to_ai_take(tmp_path):
    audio = array_audio(song_like_vocal(5), 44100)
    service, storage = build_service(tmp_path, guides__app=audio)
    run_master(service, [{"key": "guides/app"}], vocal_balance_db=0.0)
    zero = samples(read(storage))
    run_master(service, [{"key": "guides/app"}], vocal_balance_db=6.0)
    sub = samples(read(storage))
    assert np.array_equal(zero, sub)


def test_pydantic_vocal_balance_db_limits():
    from pydantic import ValidationError

    from main import MasterRequest

    floor = {"stem_keys": ["a"], "mix_settings": [], "output_key": "o"}
    assert MasterRequest(**floor).vocal_balance_db == 0.0
    for v in (-6, 0, 6):
        assert MasterRequest(**floor, vocal_balance_db=v).vocal_balance_db == v
    for v in (6.5, -6.5):
        with pytest.raises(ValidationError):
            MasterRequest(**floor, vocal_balance_db=v)
