#!/usr/bin/env python3
"""Check service_catalogue.json against spec section 1.3 and section 1.2.

Usage: check_catalogue.py <spec.md> <service_catalogue.json>
Exit 0 when every check passes, 1 otherwise. Reads only the two paths given.
"""
import hashlib
import json
import re
import sys

# Pin: sha256 of the live spec this checker was validated against (R2, T-684).
SPEC_PIN_SHA256 = "a3bcd3f63a4ea425c0c7e907b1f2aefa999f2f3f4deb876eed7ce9f3b9965eba"


def spec_table_rows(lines):
    start = next(i for i, l in enumerate(lines) if l.startswith("### 1.3 Service catalogue"))
    rows = []
    header_seen = False
    for line in lines[start + 1:]:
        if line.startswith("|"):
            if not header_seen:
                header_seen = True  # header row
                continue
            if set(line.replace("|", "").strip()) <= set("- "):
                continue  # separator row
            cells = [c.strip().replace("`", "") for c in line.strip().strip("|").split("|")]
            rows.append(cells)
        elif rows:
            break
    return rows


def spec_port_registry(lines):
    start = next(i for i, l in enumerate(lines) if l.startswith("### 1.2 Ports"))
    reg = {}
    for line in lines[start + 1:]:
        if line.startswith("### "):
            break
        m = re.match(r"\|\s*(\d{5})\s*\|\s*(.+?)\s*\|", line)
        if m:
            reg[int(m.group(1))] = m.group(2).replace("`", "")
    return reg


def main():
    spec_path, cat_path = sys.argv[1], sys.argv[2]
    raw = open(spec_path, "rb").read()
    lines = raw.decode("utf-8").splitlines()
    cat = json.load(open(cat_path, encoding="utf-8"))
    fails = []

    sha = hashlib.sha256(raw).hexdigest()
    if sha != SPEC_PIN_SHA256 or sha != cat["spec_sha256"]:
        fails.append(f"spec sha256 {sha} != catalogue {cat['spec_sha256']}")

    rows = spec_table_rows(lines)
    if len(rows) != len(cat["services"]):
        fails.append(f"spec has {len(rows)} rows, catalogue has {len(cat['services'])}")
    for row, svc in zip(rows, cat["services"]):
        name, runs_as, data_dir, delivery, autostart = row
        got = (svc["name"], svc["runs_as"], svc["data_dir"], svc["delivery"], svc["autostart"])
        want = (name, runs_as, data_dir, delivery, autostart)
        if got != want:
            fails.append(f"row mismatch: spec={want} catalogue={got}")

    reg = spec_port_registry(lines)
    if reg != {int(k): v for k, v in cat["port_registry"].items()}:
        fails.append("port registry in catalogue differs from spec 1.2")

    used = {}
    for svc in cat["services"]:
        for p in svc["ports"]:
            if p not in reg:
                fails.append(f"{svc['name']}: port {p} not in spec 1.2")
            if p in used:
                fails.append(f"port {p} used by both {used[p]} and {svc['name']}")
            used[p] = svc["name"]

    lo, hi = cat["fallback_range"]
    for p in used:
        if lo <= p <= hi:
            fails.append(f"a service port {p} lies in the fallback range")

    # Fallback ports are not default ports: a row may list them only as fallback_ports.
    fallback_used = {}
    for svc in cat["services"]:
        for p in svc.get("fallback_ports", []):
            if p not in reg:
                fails.append(f"{svc['name']}: fallback port {p} not in spec 1.2")
            if not (lo <= p <= hi) and p != 47111:
                fails.append(f"{svc['name']}: fallback port {p} is not the spec fallback")
            if p in used:
                fails.append(f"{svc['name']}: fallback port {p} is also a default port of {used[p]}")
            fallback_used[p] = svc["name"]

    # Every registry port is accounted for: used by a row, a fallback, or client-owned.
    owned = {int(k) for k in cat.get("client_owned_ports", {})}
    for p in reg:
        if p in used or p in fallback_used or p in owned:
            continue
        if lo <= p <= hi:
            continue  # free fallback range, not assigned
        fails.append(f"registry port {p} ({reg[p]}) has no owner in the catalogue")

    if fails:
        for f in fails:
            print("FAIL:", f)
        return 1
    print(f"PASS: {len(rows)} rows match spec 1.3; {len(used)} ports match spec 1.2; {len(fallback_used)} fallback port(s); spec sha ok")
    return 0


if __name__ == "__main__":
    sys.exit(main())
