"""Key estimate: chroma from an STFT correlated with Krumhansl-Kessler profiles.

estimate_key is a pure function (numpy only, no ffmpeg). It returns None when
the best key is weak (r < 0.6) or ambiguous (best - second < 0.03).
"""

import numpy as np

ESTIMATE_RATE = 22050
WINDOW = 4096
HOP = 2048
MIN_HZ = 55.0
MAX_HZ = 2000.0
MIN_R = 0.6
MIN_GAP = 0.03

TONICS = ["C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"]
KK_MAJOR = np.array(
    [6.35, 2.23, 3.48, 2.33, 4.38, 4.09, 2.52, 5.19, 2.39, 3.66, 2.29, 2.88]
)
KK_MINOR = np.array(
    [6.33, 2.68, 3.52, 5.38, 2.60, 3.53, 2.54, 4.75, 3.98, 2.69, 3.34, 3.17]
)


def _chroma(samples: np.ndarray, sample_rate: int) -> np.ndarray:
    """Time-summed 12-bin chroma vector (index 0 = C)."""
    chroma = np.zeros(12)
    if len(samples) < WINDOW:
        return chroma
    frames = np.lib.stride_tricks.sliding_window_view(samples, WINDOW)[::HOP]
    magnitude = np.abs(np.fft.rfft(frames * np.hanning(WINDOW), axis=1)).sum(axis=0)
    frequencies = np.fft.rfftfreq(WINDOW, 1.0 / sample_rate)
    selected = (frequencies >= MIN_HZ) & (frequencies <= MAX_HZ)
    midi = np.rint(69 + 12 * np.log2(frequencies[selected] / 440.0)).astype(int)
    np.add.at(chroma, midi % 12, magnitude[selected])
    return chroma


def estimate_key(samples: np.ndarray, sample_rate: int) -> tuple[str, str] | None:
    """Mono -1..1 samples to (tonic, "major"|"minor"); None if not confident."""
    chroma = _chroma(np.asarray(samples, dtype=np.float64), sample_rate)
    if not np.any(chroma) or np.std(chroma) == 0:
        return None

    candidates: list[tuple[float, str, str]] = []
    for scale, profile in (("major", KK_MAJOR), ("minor", KK_MINOR)):
        for i, tonic in enumerate(TONICS):
            r = float(np.corrcoef(chroma, np.roll(profile, i))[0, 1])
            candidates.append((r, tonic, scale))
    candidates.sort(reverse=True)

    (best, tonic, scale), (second, _, _) = candidates[0], candidates[1]
    if best < MIN_R or best - second < MIN_GAP:
        return None
    return tonic, scale
