#!/usr/bin/env python3
"""Makes bwrap-seccomp.json: Docker's default seccomp profile (default-seccomp.json,
from github.com/moby/profiles) with the syscalls bubblewrap needs allowed for a
container with no added capability. Usage: mkseccomp.py [name ...] (extra names)."""
import json, sys
ADD = ["unshare", "clone", "mount", "umount2", "pivot_root"] + sys.argv[1:]
d = json.load(open("default-seccomp.json"))
out = []
for r in d["syscalls"]:
    if r["names"] == ["clone"] and r.get("args"):          # clone, only without namespace flags
        continue
    if r.get("includes", {}).get("caps") == ["CAP_SYS_ADMIN"] and r.get("action") == "SCMP_ACT_ALLOW":
        r["names"] = [n for n in r["names"] if n not in ADD]
    out.append(r)
out.append({"names": sorted(set(ADD)), "action": "SCMP_ACT_ALLOW"})
d["syscalls"] = out
json.dump(d, open("bwrap-seccomp.json", "w"), indent=2)
