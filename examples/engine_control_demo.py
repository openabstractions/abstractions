"""Compare saved broker evidence from the Lemonade and ComfyUI demo."""

import argparse
from datetime import datetime
import json
from pathlib import Path


def read_document(path):
    with path.open(encoding="utf-8-sig") as source:
        value = json.load(source)
    if not isinstance(value, dict):
        raise ValueError(f"{path.name} must contain one JSON record")
    return value


def timestamp(record, key):
    value = record.get(key)
    if not isinstance(value, str):
        raise ValueError(f"{key} must contain the recorded UTC time")
    time = datetime.fromisoformat(value)
    if time.tzinfo is None:
        raise ValueError(f"{key} must include a time zone")
    return time


def measured_bytes(state, lease):
    holders = state.get("holders")
    if not isinstance(holders, list) or not all(isinstance(row, dict) for row in holders):
        raise ValueError("the resource sample needs its holder records")
    amounts = [
        row.get("amount") for row in holders
        if row.get("lease") == lease and row.get("evidence") == "verified"
    ]
    if any(type(amount) is not int or amount < 0 for amount in amounts):
        raise ValueError("verified holder amounts must contain non-negative byte counts")
    return sum(amounts)


def compare_capture(before, freed, after):
    """Return the measured counts represented by three records from one run."""
    attrs = freed.get("attrs")
    if not isinstance(attrs, dict) or attrs.get("oa_event") != "resource.freed":
        raise ValueError("the activity record must be a confirmed resource.freed event")
    card = attrs.get("resource")
    if not isinstance(card, str) or not card.startswith("card:") or not card[5:].isascii() or not card[5:].isdecimal():
        raise ValueError("the yield must name a graphics card")
    if before.get("resource") != card or after.get("resource") != card:
        raise ValueError("both samples and the activity record must name the same card")
    instrument = "windows-gpu-counters"
    if before.get("instrument") != instrument or after.get("instrument") != instrument:
        raise ValueError("both samples must come from the Windows GPU instrument")
    if not timestamp(before, "observed") < timestamp(freed, "time") < timestamp(after, "observed"):
        raise ValueError("the measured samples must bracket the yield event")

    previous = attrs.get("lease.private")
    granted = attrs.get("asker_lease.private")
    holder = attrs.get("holder.private")
    asker = attrs.get("asker.private")
    if not all(isinstance(value, str) and value for value in (previous, granted, holder, asker)):
        raise ValueError("the person's activity record must name both programs and leases")
    if previous == granted or holder == asker:
        raise ValueError("the yield must join distinct programs and leases")
    amount = attrs.get("amount.private")
    if not isinstance(amount, str) or not amount.isascii() or not amount.isdecimal() or int(amount) <= 0:
        raise ValueError("the event must report a positive measured byte count")

    held_before = measured_bytes(before, previous)
    held_after = measured_bytes(after, previous)
    incoming_before = measured_bytes(before, granted)
    incoming_after = measured_bytes(after, granted)
    if held_before <= held_after or incoming_before != 0 or incoming_after <= 0:
        raise ValueError("the samples must show the old lease using less memory and the new lease using memory")

    return {
        "resource": card,
        "instrument": instrument,
        "yielded_lease_before_bytes": held_before,
        "yielded_lease_after_bytes": held_after,
        "broker_confirmed_freed_bytes": int(amount),
        "granted_lease_after_bytes": incoming_after,
    }


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("before", type=Path, help="first card report from the Panel")
    parser.add_argument("freed", type=Path, help="resource.freed record from the same run")
    parser.add_argument("after", type=Path, help="second card report from the Panel")
    args = parser.parse_args()
    try:
        report = compare_capture(read_document(args.before), read_document(args.freed), read_document(args.after))
    except (OSError, ValueError) as error:
        parser.exit(1, f"{error}\n")
    print(json.dumps(report, indent=2))


if __name__ == "__main__":
    main()
