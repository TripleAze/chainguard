#!/usr/bin/env python3
"""Read or update exactly one immutable calendar image reference."""
import argparse
import re
from pathlib import Path


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("image")
    parser.add_argument("--digest")
    args = parser.parse_args()
    if not re.fullmatch(r"ghcr\.io/[a-z0-9_.-]+/[a-z0-9_.-]+", args.image):
        parser.error("expected lowercase GHCR repository")
    # The caller cannot select arbitrary files. Only the repository calendar
    # deployment manifest may be read or changed.
    manifest = Path(__file__).resolve().parents[1] / "deploy" / "deployment.yml"
    if manifest.parent.is_symlink() or manifest.is_symlink():
        parser.error("refusing a symlinked deployment manifest")
    text = manifest.read_text()
    pattern = re.compile(
        rf"^(\s*image: +){re.escape(args.image)}@(sha256:[a-f0-9]{{64}})([ \t]*)$",
        re.MULTILINE,
    )
    matches = list(pattern.finditer(text))
    if len(matches) != 1:
        parser.error("expected exactly one digest-pinned calendar image")
    if args.digest is None:
        print(f"{args.image}@{matches[0].group(2)}")
        return
    if not re.fullmatch(r"sha256:[a-f0-9]{64}", args.digest):
        parser.error("invalid candidate digest")
    updated = pattern.sub(
        lambda m: f"{m.group(1)}{args.image}@{args.digest}{m.group(3)}", text
    )
    if updated != text:
        manifest.write_text(updated)
    print(f"{args.image}@{args.digest}")


if __name__ == "__main__":
    main()
