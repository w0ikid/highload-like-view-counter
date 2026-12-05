#!/usr/bin/env python3
"""Render docs/sis4-report.md to docs/sis4-report.pdf.

Needs the `markdown` package and Google Chrome / Chromium (headless print).
  python3 benchmarks/sis4/pdf.py
"""
import os
import shutil
import subprocess
import tempfile

import markdown

ROOT = os.path.dirname(os.path.dirname(os.path.dirname(os.path.abspath(__file__))))
SRC = os.path.join(ROOT, "docs", "sis4-report.md")
DST = os.path.join(ROOT, "docs", "sis4-report.pdf")

CSS = """
@page { size: A4; margin: 16mm 15mm; }
body { font-family: 'DejaVu Sans', 'Liberation Sans', Arial, sans-serif; font-size: 10pt; line-height: 1.45; color: #1f2328; }
h1 { font-size: 19pt; margin: 0 0 6pt; }
h2 { font-size: 13.5pt; margin: 16pt 0 5pt; border-bottom: 1px solid #d0d7de; padding-bottom: 2pt; break-after: avoid; }
h3 { font-size: 11pt; margin: 11pt 0 4pt; break-after: avoid; }
table { border-collapse: collapse; margin: 6pt 0; font-size: 8.4pt; width: 100%; break-inside: avoid; }
th, td { border: 1px solid #d0d7de; padding: 2.5pt 4pt; text-align: left; vertical-align: top; }
th { background: #f6f8fa; }
code { font-family: 'DejaVu Sans Mono', monospace; font-size: 8.6pt; background: #f6f8fa; padding: 0 2px; border-radius: 3px; }
pre { background: #f6f8fa; padding: 6pt; font-size: 8pt; overflow: hidden; white-space: pre-wrap; break-inside: avoid; }
pre code { background: none; padding: 0; }
img { max-width: 100%; display: block; margin: 6pt auto; break-inside: avoid; }
blockquote { margin: 6pt 0; padding: 2pt 8pt; border-left: 3px solid #d0d7de; color: #57606a; }
"""


def main():
    with open(SRC, encoding="utf-8") as f:
        body = markdown.markdown(f.read(), extensions=["tables", "fenced_code"])
    html = f"<!DOCTYPE html><html><head><meta charset='utf-8'><style>{CSS}</style></head><body>{body}</body></html>"
    chrome = shutil.which("google-chrome") or shutil.which("chromium")
    # The HTML lives next to the report so relative image paths (sis4/*.png) work.
    with tempfile.NamedTemporaryFile("w", suffix=".html", dir=os.path.dirname(SRC), delete=False, encoding="utf-8") as f:
        f.write(html)
        tmp = f.name
    try:
        subprocess.run([chrome, "--headless=new", "--disable-gpu", "--no-pdf-header-footer",
                        f"--print-to-pdf={DST}", "file://" + tmp], check=True, capture_output=True)
    finally:
        os.unlink(tmp)
    print(DST)


if __name__ == "__main__":
    main()
