#!/bin/sh
# Renders figures/diagrams/<lang>/*.mmd to PDF (for LaTeX) and PNG (for the
# .docx export) under figures/generated/diagrams/<lang>/.
# Runs inside the minlag/mermaid-cli container; see deploy/compose/compose.thesis.yml.
set -eu

MMDC="${MMDC:-/home/mermaidcli/node_modules/.bin/mmdc}"
PUPPETEER_CONFIG="${PUPPETEER_CONFIG:-/puppeteer-config.json}"
CONFIG=figures/diagrams/mermaid-config.json

for lang in sr en; do
  out="figures/generated/diagrams/$lang"
  mkdir -p "$out"
  for src in figures/diagrams/"$lang"/*.mmd; do
    [ -e "$src" ] || continue
    name=$(basename "$src" .mmd)
    pdf="$out/$name.pdf"
    png="$out/$name.png"
    if [ "$pdf" -nt "$src" ] && [ "$png" -nt "$src" ] && [ "$pdf" -nt "$CONFIG" ]; then
      continue
    fi
    echo "render $src"
    "$MMDC" -p "$PUPPETEER_CONFIG" -c "$CONFIG" -i "$src" -o "$pdf" --pdfFit --quiet
    "$MMDC" -p "$PUPPETEER_CONFIG" -c "$CONFIG" -i "$src" -o "$png" -s 3 -b white --quiet
  done
done
