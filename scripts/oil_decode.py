#!/usr/bin/env python3
"""Inspect an offline UDS payload. No CAN or vehicle access."""
import argparse
import json
from pathlib import Path

REGISTRY = Path(__file__).resolve().parents[1] / "vehicle-packs/alfa-giulia-qv-2017/oil-verification.json"


def inspect_response(request: bytes, response: bytes) -> dict:
    lead = json.loads(REGISTRY.read_text())["leads"].get(request[1:].hex().upper())
    if request[:1] != b"\x22" or not lead:
        raise ValueError("Request must be a registered ReadDataByIdentifier lead")
    result = {"request": request.hex(), "response": response.hex(), "candidate": None,
              "parameter": lead["parameter"], "confidence": lead["confidence"],
              "measurement_validity": "unknown", "measurement_time": None}
    if not response:
        return dict(result, status="no_response")
    if len(response) == 3 and response[:2] == b"\x7f\x22":
        return dict(result, status="negative_response", negative_response_code=response[2])
    if response[:3] != b"\x62" + request[1:] or len(response) != 3 + lead["positive_data_bytes"]:
        return dict(result, status="unexpected_payload")
    start = 3 + lead["offset_bytes"]
    data = response[start:start + lead["width_bytes"]]
    if all(value == 255 for value in data):
        return dict(result, status="possible_sentinel")
    candidate = int.from_bytes(data, "big") / lead["divisor"] + lead["bias"]
    return dict(result, status="unverified_formula", candidate=candidate, unit=lead["unit"])


if __name__ == "__main__":
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("request", type=bytes.fromhex)
    parser.add_argument("response", type=bytes.fromhex, help="Reassembled UDS payload without CAN ID or ISO-TP PCI")
    arguments = parser.parse_args()
    print(json.dumps(inspect_response(arguments.request, arguments.response), indent=2))
