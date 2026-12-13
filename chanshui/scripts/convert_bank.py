#!/usr/bin/env python3
"""Convert the pinned Dubias unified_bank.json + v3e snapshot into bank.generated.json.

Field semantics are 1:1 verbatim — no matrix is recomputed here. Only model IDs
are mapped to the names this project already used, so saved reports and
requested Anthropic names keep matching.
Run from the repo root:  python scripts/convert_bank.py
"""
import copy
import hashlib
import json
import os
import sys
import shutil
import struct
from pathlib import Path

ROOT = os.path.dirname(os.path.dirname(os.path.abspath(__file__)))

NUMERIC_KEEP_MODEL = ("id", "display_name", "family", "family_name", "counts", "response_count")
ROBUST_KEEP = ("model_order", "hellinger", "ordered_blocks")
HELLINGER_KEEP = ("feature_mean", "feature_scale", "nuisance_basis", "centroids")
ORDERED_KEEP = (
    "weight",
    "feature_mean",
    "feature_scale",
    "nuisance_basis",
    "centroids",
    "environment_centroids",
)
CALIBRATION_KEEP = ("beta", "cv_accuracy")
BEHAVIORAL_KEEP = ("modelId", "family", "displayName", "refusalLadder", "formatting", "uncertainty", "sampleSize", "updatedAt")

# Dubias writes Claude versions with dots; Anthropic request names and
# the previous bank use dashes. Haiku 4.5 keeps its dated ID from the old bank.
ID_OVERRIDES = {"claude-haiku-4.5": "claude-haiku-4-5-20251001"}
# Dubias merged these two because their numbers cannot be told apart.
EXTRA_ALIASES = {"gpt-6-astra": ["gpt-6.1-sol"]}


def local_id(model):
    upstream = model["id"]
    if upstream in ID_OVERRIDES:
        return ID_OVERRIDES[upstream]
    if model["family"] == "claude":
        return upstream.replace(".", "-")
    return upstream


def convert_model(model):
    out = {k: copy.deepcopy(model[k]) for k in NUMERIC_KEEP_MODEL}
    out["id"] = local_id(model)
    aliases = [model["id"]] if out["id"] != model["id"] else []
    aliases += EXTRA_ALIASES.get(model["id"], [])
    if aliases:
        out["aliases"] = aliases
    return out


def load(path):
    with open(path, encoding="utf-8") as fh:
        return json.load(fh)


def checked_bank(source):
    raw = (Path(ROOT) / "data_ref" / "unified_bank.json").read_bytes()
    detector = (Path(ROOT) / "internal" / "fingerprint" / "shared_detector.bin").read_bytes()
    if (hashlib.sha256(raw).hexdigest() != source["trimmed_sha256"] or
            hashlib.sha256(detector).hexdigest() != source["detector_sha256"]):
        raise ValueError("Dubias source digest mismatch. Run scripts/sync-bank.cjs first.")

    # Verify the original order and counts before translating any IDs. The
    # detector stores float32 values in four successive byte planes.
    bank = json.loads(raw)
    size, = struct.unpack_from("<I", detector)
    header = json.loads(detector[4:4+size])
    start = (4 + size + 3) // 4 * 4
    width = (len(detector) - start) // 4
    counts = header["response_counts"]
    ids = [model["id"] for model in bank["models"]]
    binding = header["calibration"]["binding"]
    if not (header["schema"] == "shared-detector-v2"
            and header["bank_built_at"] == bank["built_at"] == source["built_at"]
            and header["source_reference_sha256"] == bank["reference_sha256"] == source["reference_sha256"] == binding["reference_sha256"]
            and header["base_sha256"] == binding["base_sha256"]
            and ids == bank["robust"]["model_order"] == header["model_ids"] == binding["model_ids"]
            and counts["n"] == len(ids)):
        raise ValueError("Dubias bank, detector and calibration do not match")
    for i, model in enumerate(bank["models"]):
        pos = start + counts["$f32"] + i
        count, = struct.unpack("<f", detector[pos::width])
        if model["response_count"] != count:
            raise ValueError("Dubias response_count mismatch for " + model["id"])
    return bank


def build():
    source = load(os.path.join(ROOT, "data_ref", "provenance.json"))
    bank = checked_bank(source)
    probe = load(os.path.join(ROOT, "data_ref", "probe_v3e_snapshot.json"))

    models = [convert_model(m) for m in bank["models"]]

    hell = {k: copy.deepcopy(bank["robust"]["hellinger"][k]) for k in HELLINGER_KEEP}
    ordered = {k: copy.deepcopy(bank["robust"]["ordered_blocks"][k]) for k in ORDERED_KEEP}

    calibration = {
        k: {kk: v[kk] for kk in CALIBRATION_KEEP}
        for k, v in bank["calibration"].items()
    }

    numeric = {
        "models": models,
        "robust": {"model_order": [m["id"] for m in models], "hellinger": hell, "ordered_blocks": ordered},
        "calibration": calibration,
        "method": copy.deepcopy(bank["method"]),
        "minimum_valid_numbers": bank["minimum_valid_numbers"],
    }

    behavioral_models = []
    for b in probe["baselines"]:
        behavioral_models.append({k: copy.deepcopy(b[k]) for k in BEHAVIORAL_KEEP if k in b})

    return {"numeric": numeric, "behavioral": {"models": behavioral_models}, "source": source}


def verify(out):
    num = out["numeric"]
    models = num["models"]
    assert len(models) == 84, f"numeric models: {len(models)}"
    names = set()
    for m in models:
        assert len(m["counts"]) == 355, m["id"]
        for name in [m["id"], *m.get("aliases", [])]:
            assert name not in names, f"duplicate model name: {name}"
            names.add(name)
    assert num["robust"]["model_order"] == [m["id"] for m in models], "model order"
    hell = num["robust"]["hellinger"]
    ordered = num["robust"]["ordered_blocks"]
    assert len(hell["feature_mean"]) == 355
    assert len(hell["feature_scale"]) == 355
    assert len(hell["nuisance_basis"]) == 2 and len(hell["nuisance_basis"][0]) == 355
    assert len(hell["centroids"]) == len(models) and len(hell["centroids"][0]) == 355
    assert len(ordered["feature_mean"]) == 74
    assert len(ordered["feature_scale"]) == 74
    assert len(ordered["nuisance_basis"]) == 2 and len(ordered["nuisance_basis"][0]) == 74
    assert len(ordered["centroids"]) == len(models) and len(ordered["centroids"][0]) == 74
    assert ordered["environment_centroids"], "environment centroids"
    for env in ordered["environment_centroids"]:
        assert len(env) == len(models) and all(len(row) == 74 for row in env), "environment centroids"
    assert set(num["calibration"]) == {"1", "2", "3"}, num["calibration"].keys()
    behav = out["behavioral"]["models"]
    assert len(behav) == 34, f"behavioral models: {len(behav)}"
    for b in behav:
        assert "modelId" in b and "family" in b, b


def main():
    out = build()
    verify(out)
    dest = os.path.join(ROOT, "internal", "fingerprint", "bank.generated.json")
    os.makedirs(os.path.dirname(dest), exist_ok=True)
    encoded = json.dumps(out, ensure_ascii=False, separators=(",", ":")).encode("utf-8")
    if os.path.exists(dest):
        if Path(dest).read_bytes() == encoded:
            print(f"verified {dest} ({len(encoded)} bytes)")
            return 0
        backup = os.path.join(ROOT, ".artifacts", "bank-before-conversion.json")
        os.makedirs(os.path.dirname(backup), exist_ok=True)
        shutil.copy2(dest, backup)
    temporary = dest + ".tmp"
    Path(temporary).write_bytes(encoded)
    os.replace(temporary, dest)
    print(f"wrote {dest} ({os.path.getsize(dest)} bytes)")
    return 0


if __name__ == "__main__":
    sys.exit(main())
