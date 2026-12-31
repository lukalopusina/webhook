# Thesis build image: LuaLaTeX + biber + latexmk + Carlito (metric-compatible
# with Calibri, required by the faculty template) + pandoc for the .docx fallback.
# TeX Live version is pinned by the Debian release.
FROM debian:trixie-slim

ENV DEBIAN_FRONTEND=noninteractive

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      texlive-luatex \
      texlive-latex-base \
      texlive-latex-recommended \
      texlive-latex-extra \
      texlive-fonts-recommended \
      texlive-bibtex-extra \
      texlive-science \
      texlive-lang-english \
      texlive-lang-european \
      texlive-lang-cyrillic \
      biber \
      latexmk \
      fonts-crosextra-carlito \
      fonts-dejavu-core \
      pandoc \
      python3 \
      make \
 && rm -rf /var/lib/apt/lists/*

# The container runs as the host user (see deploy/compose/compose.thesis.yml),
# so the font cache must live in a location every UID can read and write.
ENV TEXMFVAR=/var/cache/texmf-var \
    HOME=/tmp

RUN mkdir -p "$TEXMFVAR" \
 && luaotfload-tool --update \
 && printf '%s\n' \
      '\documentclass{article}' \
      '\usepackage{fontspec}' \
      '\setmainfont{Carlito}' \
      '\setmonofont{DejaVu Sans Mono}' \
      '\begin{document}Carlito \textbf{bold} \textit{italic} \texttt{mono} čćšžđ\end{document}' \
      > /tmp/warm.tex \
 && cd /tmp && lualatex -interaction=nonstopmode warm.tex >/dev/null \
 && rm -f /tmp/warm.* \
 && chmod -R a+rwX "$TEXMFVAR"

WORKDIR /work/thesis

CMD ["make", "all"]
