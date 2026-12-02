"""Key estimate tests: synthetic sine triads, no network, no ffmpeg."""

import numpy as np

from services.key import estimate_key

SAMPLE_RATE = 22050


def _frequency(midi):
    return 440.0 * 2 ** ((midi - 69) / 12)


def chord_sequence(chords, seconds=2.0):
    """Each chord is a list of MIDI notes played as summed sines."""
    t = np.arange(int(SAMPLE_RATE * seconds)) / SAMPLE_RATE
    chunks = [
        sum(np.sin(2 * np.pi * _frequency(m) * t) for m in chord) / len(chord)
        for chord in chords
    ]
    return np.concatenate(chunks) * 0.8


def test_detects_c_major():
    c, f, g = [60, 64, 67], [65, 69, 72], [67, 71, 74]
    assert estimate_key(chord_sequence([c, f, g, c]), SAMPLE_RATE) == ("C", "major")


def test_detects_a_minor():
    am, dm, e = [57, 60, 64], [62, 65, 69], [64, 68, 71]
    assert estimate_key(chord_sequence([am, dm, e, am]), SAMPLE_RATE) == ("A", "minor")


def test_noise_gives_no_key():
    rng = np.random.default_rng(3)
    assert estimate_key(rng.normal(size=SAMPLE_RATE * 8) * 0.3, SAMPLE_RATE) is None


def test_silence_gives_no_key():
    assert estimate_key(np.zeros(SAMPLE_RATE * 4), SAMPLE_RATE) is None
