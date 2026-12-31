# Result charts of the thesis (tools/charts.py), in the thesis font (Carlito).
FROM python:3.13-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends fonts-crosextra-carlito \
 && rm -rf /var/lib/apt/lists/* \
 && pip install --no-cache-dir matplotlib==3.10.8

ENV MPLCONFIGDIR=/tmp/matplotlib
