#!/usr/bin/env python3
"""Rebuild betterleaks.json from a betterleaks release.

usage: update.py <betterleaks source dir> <version>

Takes the rules that recognise one provider's format. Left out: generic rules,
which scan.go covers with the user as the judge; rules betterleaks itself does
not report alone; and every "validate" script, because those send the secret to
its provider.
"""
import json, pathlib, re, shutil, sys, tomllib

source, version = pathlib.Path(sys.argv[1]), sys.argv[2]
here = pathlib.Path(__file__).parent
rules = []
for r in tomllib.loads((source / "config" / "betterleaks.toml").read_text())["rules"]:
    if "regex" not in r or "path" in r or r.get("skipReport") or r["confidence"] == "low":
        continue
    if r["id"].startswith("generic") or r["id"] == "private-key" or not r.get("keywords"):
        continue
    floor = re.match(r'\s*entropy\(finding\["secret"\]\)\s*<=?\s*([\d.]+)', r.get("filter", ""))
    rule = {"id": r["id"], "regex": r["regex"], "keywords": sorted({k.lower() for k in r["keywords"]})}
    if floor:
        rule["entropy"] = float(floor.group(1))
    if r.get("valueGroup"):
        rule["group"] = r["valueGroup"]
    rules.append(rule)
rules.sort(key=lambda r: r["id"])
lines = ",\n".join(json.dumps(r, ensure_ascii=False) for r in rules)
(here / "betterleaks.json").write_text('{"version": %s, "rules": [\n%s\n]}\n' % (json.dumps(version), lines))
shutil.copyfile(source / "LICENSE", here / "LICENSE.betterleaks")
print(len(rules), "rules")
