"""Vokal zinciri testleri: sentetik sinyal, ag ve ffmpeg yok."""

import time

import numpy as np
import pyloudnorm
import pytest
from pedalboard import LowpassFilter, Pedalboard

from services import vocal_chain
from services.vocal_chain import (
    BANDS_HZ,
    RATE,
    active_mask,
    apply_curve,
    gate,
    ltas_db,
    match_curve_db,
    mix_vocal,
    movavg,
    process_vocal,
)


def sloped_pink_noise(slope_db_octave):
    """Belirlenimli (seed 1) pembe gurultu; 1 kHz ustu icin oktav basina egim."""
    rng = np.random.default_rng(1)
    n = RATE * 10
    spec = np.fft.rfft(rng.standard_normal(n))
    f = np.fft.rfftfreq(n, 1 / RATE)
    f[0] = 1.0
    gain_db = slope_db_octave * np.log2(np.maximum(f, 1000.0) / 1000.0)
    spec = spec / np.sqrt(f) * 10 ** (gain_db / 20)
    x = np.fft.irfft(spec, n)
    return (x / np.abs(x).max() * 0.5).astype(np.float32)


def test_key_mapping_approaches_reference():
    phone = sloped_pink_noise(-2.0)
    ref = sloped_pink_noise(1.0)
    curve = match_curve_db(ltas_db(phone, RATE), ltas_db(ref, RATE))
    out = apply_curve(phone, RATE, curve)
    assert out.dtype == np.float32 and len(out) == len(phone)
    diff = ltas_db(out, RATE) - ltas_db(ref, RATE)
    band = (BANDS_HZ >= 200) & (BANDS_HZ <= 10000)
    diff -= np.median(diff[(BANDS_HZ >= 500) & (BANDS_HZ <= 1500)])
    assert np.all(np.abs(diff[band]) <= 1.5)


def test_key_mapping_keeps_limits():
    ref = np.where(BANDS_HZ > 4000, 30.0, np.where(BANDS_HZ < 300, -30.0, 0.0))
    curve = match_curve_db(np.zeros(27), ref)
    assert curve.max() == 12 and curve.min() == -10
    assert np.all(curve[BANDS_HZ > 12000] == curve[BANDS_HZ <= 12000][-1])


def test_silent_input_ltas_finite():
    assert np.all(np.isfinite(ltas_db(np.zeros(RATE), RATE)))
    assert np.all(ltas_db(np.zeros(RATE), RATE) == -120)


def test_movavg_linear_time():
    x = np.ones(RATE * 240, dtype=np.float32)
    t = time.process_time()
    movavg(x, int(0.4 * RATE))
    assert time.process_time() - t < 2.0


def rms_db(x):
    return 10 * np.log10(np.mean(np.asarray(x, np.float64) ** 2) + 1e-20)


def band_db(x, lo, hi):
    p = np.abs(np.fft.rfft(np.asarray(x, np.float64))) ** 2
    f = np.fft.rfftfreq(len(x), 1 / RATE)
    return 10 * np.log10(p[(f >= lo) & (f <= hi)].sum() + 1e-20)


def lufs(x2):
    return pyloudnorm.Meter(RATE).integrated_loudness(x2.T)


def atten_db(out, ref, t0, t1):
    a, b = int(t0 * RATE), int(t1 * RATE)
    n = np.arange(b - a) / RATE
    k = np.exp(-2j * np.pi * 200 * n)
    ref1 = ref[0] if ref.ndim == 2 else ref
    return 20 * np.log10(
        np.abs(np.sum(ref1[a:b] * k)) / np.abs(np.sum(out[0][a:b] * k))
    )


def saw_wave(freq, n):
    t = np.arange(n) / RATE
    return (2 * ((t * freq) % 1.0) - 1).astype(np.float32)


def make_voc():
    n = 6 * RATE
    x = saw_wave(220, n) * 0.3
    t = np.arange(n) / RATE
    x[(t % 1.5) >= 1.0] = 0
    return x.astype(np.float32)


def make_inst(n=6 * RATE):
    t = np.arange(n) / RATE
    m = 0.5 * np.sin(2 * np.pi * 150 * t) + 0.5 * np.sin(2 * np.pi * 300 * t)
    m = m / np.sqrt(np.mean(m**2)) * 10 ** (-20 / 20) / 1.0
    return np.stack([m, m]).astype(np.float32)


def test_gate_lowers_gaps_keeps_tone():
    n = 6 * RATE
    t = np.arange(n) / RATE
    rng = np.random.default_rng(3)
    x = rng.standard_normal(n) * 10 ** (-60 / 20)
    burst = (t % 1.0) < 0.5
    tone = np.sin(2 * np.pi * 440 * t)
    tone *= 10 ** (-18 / 20) / np.sqrt(np.mean(tone[burst] ** 2))
    x = (x + np.where(burst, tone, 0)).astype(np.float32)
    out = gate(x, RATE)
    gaps = ((t % 1.0) >= 0.6) & ((t % 1.0) < 0.95) & (t > 1)
    mid = ((t % 1.0) >= 0.15) & ((t % 1.0) < 0.4) & (t > 1)
    assert rms_db(out[gaps]) <= rms_db(x[gaps]) - 20
    # The spec's 2x HPF 110 Hz alone costs 0.526 dB at 440 Hz (spec 6: 0.6 dB
    # against the input), so the gate itself is pinned against the HPF-only output.
    hpf_only = vocal_chain._hpf2(x, RATE, vocal_chain.HPF_HZ)
    assert abs(rms_db(out[mid]) - rms_db(hpf_only[mid])) <= 0.1


def test_air_adds_energy_above_8khz():
    saw = saw_wave(220, 6 * RATE) * 0.3
    lp = Pedalboard([LowpassFilter(4000) for _ in range(4)])
    saw = lp(saw.astype(np.float32), RATE)
    out = process_vocal(saw, RATE, ltas_db(saw, RATE))
    gain_8_12 = band_db(out.dry, 8000, 12000) - band_db(saw, 8000, 12000)
    gain_1_3 = band_db(out.dry, 1000, 3000) - band_db(saw, 1000, 3000)
    assert gain_8_12 - gain_1_3 >= 10


def test_vocal_2_lu_ahead_of_instrumental():
    voc, inst = make_voc(), make_inst()
    ref = ltas_db(voc, RATE)
    out = process_vocal(voc, RATE, ref)
    _, lv = mix_vocal(out, inst, RATE)
    act = active_mask(out.dry, RATE)
    v = out.stereo * 10 ** (lv["vocal_gain_db"] / 20)
    assert abs(lufs(v[:, act]) - lufs(inst[:, act]) - 2.0) <= 0.3


def test_squash_at_most_1_5_db():
    n = 6 * RATE
    t = np.arange(n) / RATE
    inst = np.sin(2 * np.pi * 200 * t) * 0.1
    inst200 = np.stack([inst, inst]).astype(np.float32)
    burst = np.sin(2 * np.pi * 3000 * t) * 0.3
    burst[(t < 2) | (t >= 4)] = 0
    burst = burst.astype(np.float32)
    ref = ltas_db(burst, RATE)
    mix, _ = mix_vocal(process_vocal(burst, RATE, ref), inst200, RATE)
    assert 1.0 <= atten_db(mix, inst200, 2.5, 3.5) <= 1.6
    assert atten_db(mix, inst200, 0.2, 1.0) <= 0.1


def test_silent_take_does_not_break_chain():
    ref = ltas_db(make_voc(), RATE)
    out = process_vocal(np.zeros(int(0.3 * RATE), np.float32), RATE, ref)
    mix, _ = mix_vocal(out, make_inst(), RATE)
    assert np.all(np.isfinite(mix))


def test_same_input_same_output():
    voc = make_voc()
    ref = ltas_db(voc, RATE)
    a = process_vocal(voc, RATE, ref)
    b = process_vocal(voc, RATE, ref)
    assert np.array_equal(a.stereo, b.stereo)


# --- finalize_loudness -------------------------------------------------------


def _noise(seconds, magnitude, rate=48000, seed=0):
    rng = np.random.default_rng(seed)
    return (rng.standard_normal((2, int(seconds * rate))) * magnitude).astype(
        np.float32
    )


@pytest.mark.parametrize("target,ceiling", [(-14, -1.0), (-12, -0.5), (-10, -0.3)])
def test_finalize_reaches_target_peak_stays_under_ceiling(target, ceiling):
    thin = _noise(5, 0.02)
    peaky = thin.copy()
    peaky[:, ::4800] *= 40
    for x in (thin, peaky):
        out, lufs, peak_db = vocal_chain.finalize_loudness(x, 48000, target, ceiling)
        assert lufs == pytest.approx(target, abs=0.3)
        measured = 20 * np.log10(np.max(np.abs(out)))
        assert measured <= ceiling + 1e-4
        assert peak_db == pytest.approx(measured, abs=1e-3)


def test_finalize_limiter_makeup_gain_does_not_exceed_ceiling():
    # Very loud input: limiter cikisi tavandan yuksek olsa bile olceklenir.
    x = np.clip(_noise(3, 0.5), -1, 1)
    out, _, peak_db = vocal_chain.finalize_loudness(x, 48000, -10, -0.3)
    assert np.max(np.abs(out)) <= 10 ** (-0.3 / 20) + 1e-6
    assert peak_db <= -0.3 + 1e-4


def test_finalize_silent_input_unchanged():
    x = np.zeros((2, 4800), dtype=np.float32)
    out, lufs, peak_db = vocal_chain.finalize_loudness(x, 48000, -14, -1.0)
    assert np.array_equal(out, x)
    assert lufs == -70.0
    assert peak_db == float("-inf")


def test_lufs_matches_pyloudnorm():
    """Blok blok olcum, tum diziyi suzen pyloudnorm ile ayni deger."""
    rng = np.random.default_rng(3)
    t = np.arange(48000 * 6) / 48000
    left = 0.2 * np.sin(2 * np.pi * 220 * t) * (1 + np.sin(2 * np.pi * 0.7 * t))
    x = np.stack([left, 0.5 * left + 0.01 * rng.standard_normal(len(t))]).astype(
        np.float32
    )
    expected = pyloudnorm.Meter(48000).integrated_loudness(x.T)
    assert vocal_chain._lufs(x, 48000) == pytest.approx(expected, abs=0.01)

    mask = np.abs(x[0]) > 0.1
    expected = pyloudnorm.Meter(48000).integrated_loudness(x[:, mask].T)
    assert vocal_chain._lufs(x, 48000, mask) == pytest.approx(expected, abs=0.01)


def test_lufs_signal_shorter_than_one_block_is_minus_infinity():
    x = np.zeros((2, 1000), dtype=np.float32)
    assert vocal_chain._lufs(x, 48000) == float("-inf")


def _percussive(seconds=6, rate=48000):
    """Kick + gurultu: hizli geciciler, 4 turda yakinsamayan sinyal."""
    rng = np.random.default_rng(5)
    n = int(seconds * rate)
    x = rng.standard_normal(n) * 0.02
    t = np.arange(int(0.12 * rate)) / rate
    kick = np.sin(2 * np.pi * (140 * np.exp(-t * 18) + 45) * t) * np.exp(-t * 22)
    for a in range(0, n - len(kick), rate // 2):
        x[a : a + len(kick)] += 0.9 * kick
    return np.stack([x, x * 0.9]).astype(np.float32)


@pytest.mark.parametrize("target,ceiling", [(-14, -1.0), (-12, -0.5), (-10, -0.3)])
def test_finalize_single_sample_over_ceiling_within_target_does_not_miss_target(
    target, ceiling
):
    """Hedefin +0.25 LU ustunde, tek ornek tavanin ustunde: son olcek hedefi kaydirmamali."""
    x = _noise(6, 0.02)
    x *= np.float32(10 ** ((target + 0.25 - vocal_chain._lufs(x, 48000)) / 20))
    x[0, 1000] = 10 ** (-0.09 / 20)  # one sample at -0.09 dBFS
    out, lufs, peak_db = vocal_chain.finalize_loudness(x, 48000, target, ceiling)
    assert abs(lufs - target) <= 0.5
    assert abs(vocal_chain._lufs(out, 48000) - lufs) < 1e-3
    assert peak_db <= ceiling + 1e-4


@pytest.mark.parametrize("target,ceiling", [(-14, -1.0), (-12, -0.5), (-10, -0.3)])
def test_finalize_percussive_signal_within_half_lu_of_target(target, ceiling):
    out, lufs, peak_db = vocal_chain.finalize_loudness(
        _percussive(), 48000, target, ceiling
    )
    assert abs(lufs - target) <= 0.5
    assert abs(vocal_chain._lufs(out, 48000) - lufs) < 1e-3
    assert peak_db <= ceiling + 1e-4


def test_finalize_leaves_input_unchanged():
    x = _percussive()
    copy = x.copy()
    vocal_chain.finalize_loudness(x, 48000, -10, -0.3)
    assert np.array_equal(x, copy)


@pytest.mark.parametrize("balance", [-3.0, 3.0])
def test_balance_moves_vocal_forward_by_balance(balance):
    voc, inst = make_voc(), make_inst()
    out = process_vocal(voc, RATE, ltas_db(voc, RATE))
    _, info = mix_vocal(out, inst, RATE, balance_db=balance)
    act = active_mask(out.dry, RATE)
    v = out.stereo * 10 ** (info["vocal_gain_db"] / 20)
    assert abs(lufs(v[:, act]) - lufs(inst[:, act]) - (2.0 + balance)) <= 0.3


def test_balance_zero_gives_old_result():
    voc, inst = make_voc(), make_inst()
    out = process_vocal(voc, RATE, ltas_db(voc, RATE))
    a, _ = mix_vocal(out, inst.copy(), RATE)
    b, _ = mix_vocal(out, inst.copy(), RATE, balance_db=0.0)
    assert np.array_equal(a, b)
