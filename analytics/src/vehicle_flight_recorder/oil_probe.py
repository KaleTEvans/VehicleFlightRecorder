"""Replay the allowlisted parked oil experiment independently of the Go decoder."""

COMMANDS = {}
for target in ("17", "10"):
    COMMANDS[f"oil_header_{target}"] = f"ATSH18DA{target}F1\r".encode()
    for did in ("3A41", "3A48", "0202"):
        COMMANDS[f"oil_{target}_{did.lower()}"] = f"22{did}\r".encode()
COMMANDS["oil_header_restore"] = b"ATSH18DB33F1\r"


def replay(tx, received, anchor):
    _, target, identifier = tx["key"].split("_")
    did = identifier.upper()
    cmd = COMMANDS[tx["key"]].strip()
    result = {
        "transaction_id": tx["id"], "did": did, "request_can": f"18DA{target}F1",
        "request_hex": cmd.decode(), "received_unix_ms": None,
        "response_latency_ns": None, "confidence": "experimental",
        "payload_length": 0, "status": tx["outcome"], "candidate_value": None,
    }
    if not received or tx["sent_ns"] is None:
        return result
    ns = received[-1][0]["monotonic_ns"]
    result.update(received_unix_ms=anchor + ns // 1_000_000,
                  response_latency_ns=ns - tx["sent_ns"], status="protocol_error")
    frame = b"".join(data for _, data in received)
    if not frame.endswith(b">") or frame.count(b">") != 1:
        return result
    body = frame[:-1]
    if b"".join(body.upper().split()) == b"NODATA":
        result["status"] = "no_data"
        return result
    expected_ecu = f"18DAF1{target}"
    payload = b""
    size = sequence = 0
    for line in body.replace(b"\n", b"\r").split(b"\r"):
        line = b"".join(line.upper().split())
        if not line or line == cmd:
            continue
        if line[:8] != expected_ecu.encode() or (size and len(payload) == size):
            return result
        try:
            data = bytes.fromhex(line[8:].decode("ascii"))
        except (UnicodeError, ValueError):
            return result
        if not 2 <= len(data) <= 8:
            return result
        result["response_can"] = expected_ecu
        if not size and data[0] >> 4 == 0 and 1 <= data[0] < len(data):
            size = data[0]
            payload = data[1:1+size]
        elif not size and data[0] >> 4 == 1 and len(data) == 8:
            size = (data[0] & 15) * 256 + data[1]
            if not 8 <= size <= 512:
                return result
            payload, sequence = data[2:], 1
        elif size > len(payload) and data[0] == 0x20 | sequence and len(data)-1 >= min(7, size-len(payload)):
            payload += data[1:1+size-len(payload)]
            sequence = (sequence + 1) % 16
        else:
            return result
    result["payload_length"] = len(payload)
    if payload:
        result["payload_hex"] = payload.hex()
    if len(payload) != size or size < 3:
        return result
    if size == 3 and payload[:2] == b"\x7f\x22":
        result.update(status="negative_response", negative_response_code=payload[2:].hex())
        return result
    if payload[:3] != b"\x62" + bytes.fromhex(did):
        return result
    width = 4 if did == "0202" else 2
    if size != 3 + width:
        result["status"] = "positive_unverified_length"
        return result
    value = int.from_bytes(payload[-2:], "big")
    if value == 65535:
        result["status"] = "positive_possible_sentinel"
        return result
    candidate, unit = {"3A41": (value, "mL"), "3A48": (value/32, "mm"),
                       "0202": (value/10-40, "degC")}[did]
    result.update(status="positive_candidate", candidate_value=candidate, unit=unit)
    return result
