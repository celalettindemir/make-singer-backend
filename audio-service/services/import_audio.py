"""Measures BPM and key of a user-uploaded source song ("bring your own song")."""

import asyncio
import json
import os
import tempfile
from pathlib import Path
from typing import Any

import numpy as np
from pydub import AudioSegment

from .analysis import mono_samples
from .guide import ANALYSIS_RATE, build_lines, match_words, segment_notes, track_pitch
from .key import estimate_key
from .storage import StorageService
from .tempo import estimate_tempo

ESTIMATE_RATE = 22050
# A male-range pass that lands this high means the singer is female.
FEMALE_MEDIAN_HZ = 250.0
GUIDE_RATE = ANALYSIS_RATE
# /import-prepare decodes at most this many seconds: core refuses anything
# above 480.5 s, so a longer file only has to read as "too long" without being
# decoded whole into memory (a 50 MiB file can be an hour of PCM).
SOURCE_LIMIT_S = 482


class ImportUnreadable(Exception):
    """File could not be decoded as audio."""


class ImportAudioService:
    def __init__(self, storage: StorageService | None = None):
        self.storage = storage

    async def measure(self, input_key: str) -> dict[str, Any]:
        # Blocking work (decode, analysis) must stay off the event loop.
        return await asyncio.to_thread(self._measure, input_key)

    def _measure(self, input_key: str) -> dict[str, Any]:
        audio = self._decode(input_key)
        audio = audio.set_channels(1).set_frame_rate(ESTIMATE_RATE)
        samples = mono_samples(audio)
        key_estimate = estimate_key(samples, ESTIMATE_RATE)
        return {
            "bpm": estimate_tempo(samples, ESTIMATE_RATE),
            "key": {"tonic": key_estimate[0], "scale": key_estimate[1]}
            if key_estimate
            else None,
        }

    def _decode(self, input_key: str, limit_s: float | None = None) -> AudioSegment:
        if not self.storage:
            raise RuntimeError("Storage service not configured")

        ext = os.path.splitext(input_key)[1] or ".mp3"
        with tempfile.TemporaryDirectory() as tmpdir:
            input = os.path.join(tmpdir, "input" + ext)
            self.storage.download_key_to_file(input_key, input)
            try:
                if limit_s is None:
                    return AudioSegment.from_file(input)
                return AudioSegment.from_file(input, duration=limit_s)
            except Exception as e:  # pydub raises many types
                raise ImportUnreadable(str(e)) from e

    async def prepare(self, input_key: str) -> dict[str, Any]:
        """Reports the decoded duration, decoding at most SOURCE_LIMIT_S seconds."""
        return await asyncio.to_thread(self._prepare, input_key)

    def _prepare(self, input_key: str) -> dict[str, Any]:
        return {"duration_ms": len(self._decode(input_key, SOURCE_LIMIT_S))}

    async def notes(
        self,
        vocal_key: str,
        words: list[dict[str, Any]],
        sections: list[dict[str, Any]],
        bpm: float,
        notes_key: str,
    ) -> dict[str, Any]:
        """Guide note strip from the separated vocal; same clock, offset 0."""
        return await asyncio.to_thread(
            self._notes, vocal_key, words, sections, bpm, notes_key
        )

    def _notes(
        self,
        vocal_key: str,
        words: list[dict[str, Any]],
        sections: list[dict[str, Any]],
        bpm: float,
        notes_key: str,
    ) -> dict[str, Any]:
        """Guide note strip from the separated vocal; same clock, offset 0."""
        audio = self._decode(vocal_key).set_channels(1).set_frame_rate(GUIDE_RATE)
        samples = np.array(audio.get_array_of_samples(), dtype=np.float64)
        samples /= float(1 << (8 * audio.sample_width - 1))

        midi = track_pitch(samples, GUIDE_RATE, "m")
        voiced = midi[~np.isnan(midi)]
        if (
            len(voiced)
            and 440.0 * 2 ** ((np.median(voiced) - 69) / 12) >= FEMALE_MEDIAN_HZ
        ):
            midi = track_pitch(samples, GUIDE_RATE, "f")
            voiced = midi[~np.isnan(midi)]

        note_events = segment_notes(midi)
        section_inputs = [{"id": s["id"], "lines": s["lines"]} for s in sections]
        times, _unmatched = match_words(words, section_inputs)
        lines = build_lines(note_events, section_inputs, times, bpm)
        range = (
            [int(np.percentile(voiced, 5)), int(np.percentile(voiced, 95))]
            if len(voiced)
            else None
        )
        doc = {
            "version": 1,
            "offsetMs": 0,
            "pitchShiftSemitones": 0,
            "rangeMidi": range,
            "lines": lines,
        }
        with tempfile.TemporaryDirectory() as tmpdir:
            path = os.path.join(tmpdir, "notes.json")
            Path(path).write_text(json.dumps(doc, ensure_ascii=False), encoding="utf-8")
            notes_url = self.storage.upload_file(notes_key, path, "application/json")
        return {
            "notes_url": notes_url,
            "range_midi": range,
            "lines_matched": sum(1 for s in lines if s["startMs"] is not None),
        }
