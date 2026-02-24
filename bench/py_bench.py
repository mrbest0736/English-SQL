#!/usr/bin/env python3
"""
py_bench.py – baseline Python implementation of the English-SQL copy benchmark.

Copies 10 000 × 1 KB files using shutil.copy and reports elapsed time.
No third-party libraries – only Python's standard library.
"""

import os
import shutil
import tempfile
import time

NUM_FILES  = 10_000
FILE_SIZE  = 1_024   # bytes


def create_source_files(directory: str) -> None:
    payload = b"A" * FILE_SIZE
    for i in range(NUM_FILES):
        path = os.path.join(directory, f"file_{i:05d}.dat")
        with open(path, "wb") as fh:
            fh.write(payload)


def main() -> None:
    with tempfile.TemporaryDirectory() as src_dir, \
         tempfile.TemporaryDirectory() as dst_dir:

        print(f"Creating {NUM_FILES} × {FILE_SIZE}-byte files …")
        create_source_files(src_dir)

        print("Starting copy benchmark …")
        start = time.perf_counter()
        for fname in os.listdir(src_dir):
            shutil.copy(
                os.path.join(src_dir, fname),
                os.path.join(dst_dir, fname),
            )
        elapsed = time.perf_counter() - start

        copied = len(os.listdir(dst_dir))
        print(f"Copied {copied} files.")
        print(f"\n=== Python shutil.copy: {elapsed:.3f} s ===")


if __name__ == "__main__":
    main()
