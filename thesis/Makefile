# Runs inside the thesis container (or on any machine with TeX Live installed).
# From the repository root, prefer `make thesis`, which also renders diagrams.

LATEXMK     = latexmk -lualatex -cd -interaction=nonstopmode -halt-on-error -file-line-error
THESIS_LANG ?= sr
REFDOC      ?= common/Diplomski_TEMPLATE.docx

.PHONY: all sr en docx watch clean

all: sr en

sr en:
	$(LATEXMK) -outdir=../build/$@ -jobname=thesis-$@ $@/main.tex
	cp build/$@/thesis-$@.pdf build/thesis-$@.pdf

# Best-effort Word export of one language version (default: Serbian).
docx:
	mkdir -p build/pandoc
	python3 tools/flatten_for_pandoc.py $(THESIS_LANG) > build/pandoc/thesis-$(THESIS_LANG).tex
	pandoc build/pandoc/thesis-$(THESIS_LANG).tex \
	  --from latex \
	  --to docx \
	  --citeproc \
	  --bibliography common/references.bib \
	  --csl common/ieee.csl \
	  --number-sections \
	  --default-image-extension=png \
	  --resource-path=figures/generated/diagrams/$(THESIS_LANG):figures/generated/charts/$(THESIS_LANG):figures/static \
	  $(if $(wildcard $(REFDOC)),--reference-doc=$(REFDOC),) \
	  --output build/thesis-$(THESIS_LANG).docx

# Rebuild one language version on every save.
watch:
	$(LATEXMK) -pvc -view=none -outdir=../build/$(THESIS_LANG) -jobname=thesis-$(THESIS_LANG) $(THESIS_LANG)/main.tex

clean:
	rm -rf build
