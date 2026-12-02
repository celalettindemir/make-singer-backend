"""Local timing/memory gate for the Demucs separation service.

Usage: python scripts/measure_separation.py <file> | --synthetic 240
Prints one JSON line: duration_s, load_s, separate_s, peak_rss_mib, threads.
"""

import argparse
import json
import os
import resource
import sys
import tempfile
import time

import numpy as np
from scipy.io import wavfile

sys.path.insert(0, os.path.join(os.path.dirname(os.path.abspath(__file__)), ".."))

from services.separation import SAMPLE_RATE, _decode, load_demucs, separate_waveform


def make_synthetic(sure_s: int, path: str) -> None:
    """Writes a busy stereo test signal: vibrato melody, bass, drums, pads."""
    rng = np.random.default_rng(7)
    n = sure_s * SAMPLE_RATE
    t = np.arange(n) / SAMPLE_RATE
    note_events = np.array([220.0, 247.0, 262.0, 294.0, 330.0, 294.0, 262.0, 247.0])
    f0 = note_events[(t // 0.5).astype(int) % len(note_events)]
    vib = 1 + 0.01 * np.sin(2 * np.pi * 5.5 * t)
    phase = 2 * np.pi * np.cumsum(f0 * vib) / SAMPLE_RATE
    melody = 0.3 * (np.sin(phase) + 0.3 * np.sin(2 * phase) + 0.1 * np.sin(3 * phase))
    bass = 0.3 * np.sin(2 * np.pi * 55.0 * (1 + (t // 2 % 2) * 0.5) * t)
    step = int(SAMPLE_RATE * 0.5)  # 120 BPM: one beat every 0.5 s
    drums = np.zeros(n)
    burst = rng.standard_normal(step) * np.exp(-np.arange(step) / (0.04 * SAMPLE_RATE))
    for i in range(0, n - step, step):
        drums[i : i + step] += 0.4 * burst
    pad = 0.1 * sum(np.sin(2 * np.pi * f * t) for f in (130.8, 164.8, 196.0))
    left = melody + bass + drums + pad
    right = melody * 0.8 + bass + np.roll(drums, 300) + pad * 1.1
    mix = np.stack([left, right], axis=1)
    mix = mix / max(1e-9, np.abs(mix).max()) * 0.8
    wavfile.write(path, SAMPLE_RATE, (mix * 32767).astype(np.int16))


def main() -> None:
    p = argparse.ArgumentParser()
    p.add_argument("dosya", nargs="?")
    p.add_argument("--synthetic", type=int, metavar="SANIYE")
    args = p.parse_args()
    if not args.file and not args.synthetic:
        p.error("give a file or --synthetic SECONDS")

    with tempfile.TemporaryDirectory() as tmp:
        path = args.file
        if args.synthetic:
            path = os.path.join(tmp, "sentetik.wav")
            make_synthetic(args.synthetic, path)
        waveform = _decode(path)

        t0 = time.perf_counter()
        model = load_demucs()
        load_s = time.perf_counter() - t0

        t0 = time.perf_counter()
        separate_waveform(waveform, model)
        separate_s = time.perf_counter() - t0

    # Linux reports KiB (macOS would report bytes).
    peak_mib = resource.getrusage(resource.RUSAGE_SELF).ru_maxrss / 1024
    print(
        json.dumps(
            {
                "duration_s": round(waveform.shape[1] / SAMPLE_RATE, 1),
                "load_s": round(load_s, 1),
                "separate_s": round(separate_s, 1),
                "peak_rss_mib": round(peak_mib),
                "threads": int(os.getenv("TORCH_THREADS", "2")),
            }
        )
    )


if __name__ == "__main__":
    main()
