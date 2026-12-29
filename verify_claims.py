"""Checks README.md against the raw results. Exit code 1 if anything does not match.

1. results/summary.json is computed again from the raw request, event and sample files.
2. README.md is rendered again from README.tmpl.md and must be identical.
3. The template must not contain a typed-in measurement outside the sections that
   describe the setup and the rules.
4. Every image that the README shows must exist.
"""
import json
import math
import os
import re
import sys

ROOT = os.path.dirname(os.path.abspath(__file__))
sys.path.insert(0, os.path.join(ROOT, "bench"))
import analyze  # noqa: E402
import readme  # noqa: E402

errors = []


def same(a, b, path=""):
    if isinstance(a, dict) and isinstance(b, dict):
        for k in a.keys() | b.keys():
            if k not in a or k not in b:
                errors.append(f"summary.json: {path}/{k} exists on one side only")
            else:
                same(a[k], b[k], f"{path}/{k}")
    elif isinstance(a, list) and isinstance(b, list) and len(a) == len(b):
        for i, (x, y) in enumerate(zip(a, b)):
            same(x, y, f"{path}[{i}]")
    elif isinstance(a, (int, float)) and isinstance(b, (int, float)):
        if not math.isclose(a, b, rel_tol=1e-6, abs_tol=1e-9):
            errors.append(f"summary.json: {path} is {b}, raw data gives {a}")
    elif a != b:
        errors.append(f"summary.json: {path} is {b!r}, raw data gives {a!r}")


def read(name):
    with open(os.path.join(ROOT, name), encoding="utf8") as f:
        return f.read()


saved, template, text = json.loads(read("results/summary.json")), read("README.tmpl.md"), read("README.md")
same(json.loads(json.dumps(analyze.summarize())), saved)
if readme.render(template, saved) != text:
    errors.append("README.md differs from the rendered template; run: make report")

count, section = len(re.findall(r"\{\{[^{}]+\}\}", template)), ""
for n, line in enumerate(template.splitlines(), 1):
    if line.startswith("#"):
        section = line
    if re.search(r"setup|rules|how to run", section, re.I):
        continue
    bare = re.sub(r"\{\{[^{}]+\}\}|`[^`]*`|\]\([^)]*\)", "", line)
    if m := re.search(r"\d[\d.,]*\s?(ms|s|seconds|minutes|%|GiB|times|x)\b", bare):
        errors.append(f"README.tmpl.md:{n}: typed-in measurement '{m[0]}'")

images = re.findall(r"!\[[^\]]*\]\(([^)]+)\)", text)
errors += [f"missing image: {i}" for i in images if not os.path.exists(os.path.join(ROOT, i))]

if errors:
    print("\n".join(errors[:40]))
    sys.exit(f"{len(errors)} problem(s)")
print(f"OK: {count} numbers and {len(images)} images checked against the raw results")
