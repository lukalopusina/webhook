#!/usr/bin/env python3
"""Flatten one language version of the thesis into a single LaTeX file pandoc can read.

pandoc cannot evaluate the project's own macros (glossary terms with first-use
tracking, \\todo, \\diagram) or follow the preamble, so this script inlines
chapters, expands those macros, and wraps the body in a minimal document.

Usage: flatten_for_pandoc.py sr|en > build/pandoc/thesis-sr.tex
"""

import re
import sys
from pathlib import Path

THESIS_DIR = Path(__file__).resolve().parent.parent
SKIPPED_INPUTS = {"../common/titlepage"}
DROPPED_LINES = re.compile(
    r"^\s*\\(clearpage|tableofcontents|appendix|addcontentsline\{.*\}\{.*\}\{.*\}"
    r"|printbibliography(\[.*\])?|frontlist\{.*\}\{.*\})\s*$"
)
ABBREVIATIONS_LINE = re.compile(r"^\s*\\frontlist\{.*\}\{\\printabbreviations\}\s*$", re.MULTILINE)


def strip_comments(text: str) -> str:
    return "\n".join(re.sub(r"(?<!\\)%.*$", "", line) for line in text.splitlines())


def find_group(text: str, start: int) -> int:
    """Return the index just past the brace group opening at text[start]."""
    depth = 0
    for i in range(start, len(text)):
        if text[i] == "{":
            depth += 1
        elif text[i] == "}":
            depth -= 1
            if depth == 0:
                return i + 1
    raise ValueError(f"unbalanced braces starting at offset {start}")


def replace_macro(text: str, name: str, render) -> str:
    """Replace \\name[opt]{arg} with render(arg, opt), matching nested braces."""
    pattern = re.compile(r"\\" + name + r"(?![A-Za-z])\s*(\[[^\]]*\])?\s*\{")
    out, pos = [], 0
    while (m := pattern.search(text, pos)) is not None:
        brace = m.end() - 1
        end = find_group(text, brace)
        opt = m.group(1)[1:-1] if m.group(1) else None
        out.append(text[pos:m.start()])
        out.append(render(text[brace + 1:end - 1], opt))
        pos = end
    out.append(text[pos:])
    return "".join(out)


def inline_inputs(text: str, base: Path) -> str:
    def render(arg: str, _opt):
        if arg in SKIPPED_INPUTS:
            return ""
        path = (base / arg).with_suffix(".tex")
        return inline_inputs(strip_comments(path.read_text(encoding="utf-8")), base)

    return replace_macro(text, "input", render)


def load_glossary() -> dict:
    text = strip_comments((THESIS_DIR / "common/glossary.tex").read_text(encoding="utf-8"))
    return {
        key: {"sr": sr, "en": en}
        for key, sr, en in re.findall(r"\\defterm\{([^}]*)\}\{([^}]*)\}\{([^}]*)\}", text)
    }


def expand_terms(text: str, lang: str, glossary: dict) -> str:
    used = set()

    def full(key: str) -> str:
        entry = glossary[key]
        return entry["en"] if lang == "en" else f"{entry['sr']} (engl. {entry['en']})"

    def term(key: str, _opt) -> str:
        if key in used:
            return glossary[key][lang]
        used.add(key)
        return full(key)

    # Process in document order so first-use tracking matches the PDF.
    pattern = re.compile(r"\\(term|termfull|termshort)\{([^}]*)\}")

    def render(m):
        kind, key = m.group(1), m.group(2)
        if key not in glossary:
            sys.exit(f"unknown glossary term: {key}")
        if kind == "termfull":
            return full(key)
        if kind == "termshort":
            return glossary[key][lang]
        return term(key, None)

    return pattern.sub(render, text)


def abbreviations_chapter(lang: str) -> str:
    text = strip_comments((THESIS_DIR / "common/abbreviations.tex").read_text(encoding="utf-8"))
    text = re.sub(r"\\ifsr\{([^{}]*)\}\{([^{}]*)\}", lambda m: m.group(1 if lang == "sr" else 2), text)
    rows = []
    for abbr, en, sr in re.findall(r"\\abbr\{([^}]*)\}\{([^}]*)\}\{([^}]*)\}", text):
        expansion = en if lang == "en" else f"{en} ({sr})"
        rows.append(rf"\textbf{{{abbr}}} & {expansion} \\")
    title = "List of Abbreviations" if lang == "en" else "Spisak skraćenica"
    return "\n".join([rf"\chapter*{{{title}}}", r"\begin{tabular}{ll}", *rows, r"\end{tabular}"])


def metadata(name: str) -> str:
    text = (THESIS_DIR / "common/metadata.tex").read_text(encoding="utf-8")
    m = re.search(r"\\newcommand\{\\" + name + r"\}\{(.*)\}\s*$", text, re.MULTILINE)
    return m.group(1) if m else ""


def main() -> None:
    if len(sys.argv) != 2 or sys.argv[1] not in ("sr", "en"):
        sys.exit("usage: flatten_for_pandoc.py sr|en")
    lang = sys.argv[1]
    base = THESIS_DIR / lang

    main_tex = strip_comments((base / "main.tex").read_text(encoding="utf-8"))
    body = main_tex.split(r"\begin{document}", 1)[1].split(r"\end{document}", 1)[0]
    body = ABBREVIATIONS_LINE.sub(lambda _m: abbreviations_chapter(lang).replace("\\", "\\\\"), body)
    body = inline_inputs(body, base)
    body = expand_terms(body, lang, load_glossary())
    body = replace_macro(body, "todo", lambda arg, _opt: f"[TODO: {arg}]")
    body = replace_macro(body, "diagram", lambda arg, _opt: rf"\includegraphics{{{arg}}}")
    body = "\n".join(line for line in body.splitlines() if not DROPPED_LINES.match(line))
    # Listing paths are relative to thesis/<lang>; pandoc resolves them from thesis/.
    body = re.sub(r"(\\lstinputlisting(?:\[[^\]]*\])?\{)\.\./\.\./", r"\1../", body)

    title = metadata("thesistitlesr" if lang == "sr" else "thesistitleen")
    city = "Beograd" if lang == "sr" else "Belgrade"
    print(r"\documentclass{report}")
    print(rf"\title{{{title}}}")
    print(rf"\author{{{metadata('thesisauthor')}}}")
    print(rf"\date{{{city}, {metadata('thesisyear')}.}}")
    print(r"\begin{document}")
    print(r"\maketitle")
    print(body.strip())
    print(r"\end{document}")


if __name__ == "__main__":
    main()
