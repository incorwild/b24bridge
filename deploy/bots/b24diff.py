#!/usr/bin/env python3
"""Renders a branch diff as one HTML page that reads well on a phone.

usage: b24diff.py <worktree> <base> <branch> <out.html> [title]

The page has no scripts and loads nothing: every file is a foldable block.
"""
import html
import os
import re
import subprocess
import sys

FOLD_OVER = 400  # files with more diff lines start folded

CSS = """
:root{color-scheme:light dark;--bg:#fff;--fg:#1f2328;--mute:#656d76;--line:#d0d7de;--head:#f6f8fa;
--add:#e6ffec;--addm:#1a7f37;--del:#ffebe9;--delm:#cf222e;--hunk:#ddf4ff}
@media (prefers-color-scheme:dark){:root{--bg:#0d1117;--fg:#e6edf3;--mute:#8b949e;--line:#30363d;
--head:#161b22;--add:#12361f;--addm:#3fb950;--del:#3f1a1d;--delm:#f85149;--hunk:#121d2f}}
body{margin:0;background:var(--bg);color:var(--fg);font:15px/1.4 -apple-system,sans-serif}
header{padding:12px}h1{margin:0 0 4px;font-size:17px}.mute{color:var(--mute);font-size:13px}
details{border-top:1px solid var(--line)}
summary{position:sticky;top:0;background:var(--head);padding:10px 12px;font-size:13px;
word-break:break-all;border-bottom:1px solid var(--line)}
.a{color:var(--addm)}.d{color:var(--delm)}
.code{font:12px/1.5 ui-monospace,Menlo,monospace}
.l{display:flex}.n{flex:0 0 3.2em;text-align:right;padding-right:6px;color:var(--mute);
user-select:none;opacity:.7}
.t{flex:1;white-space:pre-wrap;overflow-wrap:anywhere;padding-right:6px;tab-size:2}
.add{background:var(--add)}.del{background:var(--del)}
.hunk{background:var(--hunk);color:var(--mute);padding:4px 8px;white-space:pre-wrap;
overflow-wrap:anywhere}
"""


def parse(diff):
    """Splits `git diff` output into files with numbered rows."""
    files, f, old, new, in_hunk = [], None, 0, 0, False
    for line in diff.split("\n"):
        if line.startswith("diff --git "):
            name = line.split(" b/", 1)[-1]
            f = {"name": name, "rows": [], "add": 0, "del": 0, "notes": []}
            files.append(f)
            in_hunk = False
        elif f is None:
            continue
        elif line.startswith("@@"):
            m = re.match(r"@@ -(\d+)(?:,\d+)? \+(\d+)", line)
            if m:
                old, new, in_hunk = int(m[1]), int(m[2]), True
                f["rows"].append(("hunk", "", line))
        elif not in_hunk:
            if line.startswith(("new file", "deleted file", "rename ", "Binary files")):
                f["notes"].append(line)
        elif line.startswith("+"):
            f["rows"].append(("add", new, line[1:]))
            f["add"] += 1
            new += 1
        elif line.startswith("-"):
            f["rows"].append(("del", old, line[1:]))
            f["del"] += 1
            old += 1
        elif line.startswith(" "):
            f["rows"].append(("ctx", new, line[1:]))
            old += 1
            new += 1
    return files


def page(title, subtitle, files):
    e = html.escape
    out = [
        "<!doctype html><html lang=ru><meta charset=utf-8>",
        "<meta http-equiv=Content-Security-Policy content=\"default-src 'none';"
        " style-src 'unsafe-inline'\">",
        "<meta name=viewport content='width=device-width,initial-scale=1'>",
        f"<title>{e(title)}</title><style>{CSS}</style><body>",
        f"<header><h1>{e(title)}</h1><div class=mute>{e(subtitle)}<br>",
        f"файлов: {len(files)}, <span class=a>+{sum(f['add'] for f in files)}</span> ",
        f"<span class=d>−{sum(f['del'] for f in files)}</span></div></header>",
    ]
    for f in files:
        opened = "" if len(f["rows"]) > FOLD_OVER else " open"
        out.append(
            f"<details{opened}><summary><b>{e(f['name'])}</b> "
            f"<span class=a>+{f['add']}</span> <span class=d>−{f['del']}</span></summary>"
            "<div class=code>"
        )
        out += [f"<div class=hunk>{e(n)}</div>" for n in f["notes"]]
        for kind, number, text in f["rows"]:
            if kind == "hunk":
                out.append(f"<div class=hunk>{e(text)}</div>")
            else:
                out.append(
                    f"<div class='l {kind}'><span class=n>{number}</span>"
                    f"<span class=t>{e(text) or ' '}</span></div>"
                )
        out.append("</div></details>")
    if not files:
        out.append("<header>изменений нет</header>")
    return "".join(out) + "\n"


def main(argv):
    if len(argv) < 5:
        sys.exit(__doc__)
    worktree, base, branch, target = argv[1:5]
    title = argv[5] if len(argv) > 5 else branch
    diff = subprocess.run(
        ["git", "-C", worktree, "-c", "core.quotepath=off", "diff", "--no-color",
         "--no-ext-diff", "--src-prefix=a/", "--dst-prefix=b/", "--end-of-options",
         f"{base}...{branch}", "--"],
        check=True, capture_output=True,
    ).stdout.decode("utf-8", "replace")
    files = parse(diff)
    os.makedirs(os.path.dirname(os.path.abspath(target)), exist_ok=True)
    with open(target, "w", encoding="utf-8") as out:
        out.write(page(title, f"{branch} против {base}", files))
    print(f"{target}: файлов {len(files)}")


if __name__ == "__main__":
    main(sys.argv)
